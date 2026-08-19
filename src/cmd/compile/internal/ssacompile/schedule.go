// Copyright 2015 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ssacompile

import (
	"cmp"
	"container/heap"
	"slices"
	"sort"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ssa"
	"cmd/compile/internal/ssa/ssaop"
	"cmd/compile/internal/types"
)

const (
	ScorePhi       = iota // towards top of block
	ScoreArg              // must occur at the top of the entry block
	ScoreInitMem          // after the args - used as mark by debug info generation
	ScoreReadTuple        // must occur immediately after tuple-generating insn (or call)
	ScoreNilCheck
	ScoreMemory
	ScoreReadFlags
	ScoreDefault
	ScoreFlags
	ScoreInductionInc // an increment of an induction variable
	ScoreControl      // towards bottom of block
)

type ValHeap struct {
	a           []*ssa.Value
	score       []int8
	inBlockUses []bool
}

func (h ValHeap) Len() int      { return len(h.a) }
func (h ValHeap) Swap(i, j int) { a := h.a; a[i], a[j] = a[j], a[i] }

func (h *ValHeap) Push(x any) {
	// Push and Pop use pointer receivers because they modify the slice's length,
	// not just its contents.
	v := x.(*ssa.Value)
	h.a = append(h.a, v)
}
func (h *ValHeap) Pop() any {
	old := h.a
	n := len(old)
	x := old[n-1]
	h.a = old[0 : n-1]
	return x
}
func (h ValHeap) Less(i, j int) bool {
	x := h.a[i]
	y := h.a[j]
	sx := h.score[x.ID]
	sy := h.score[y.ID]
	if c := sx - sy; c != 0 {
		return c < 0 // lower scores come earlier.
	}
	// Note: only scores are required for correct scheduling.
	// Everything else is just heuristics.

	ix := h.inBlockUses[x.ID]
	iy := h.inBlockUses[y.ID]
	if ix != iy {
		return ix // values with in-block uses come earlier
	}

	if x.Pos != y.Pos { // Favor in-order line stepping
		return x.Pos.Before(y.Pos)
	}
	if x.Op != ssaop.OpPhi {
		if c := len(x.Args) - len(y.Args); c != 0 {
			return c > 0 // smaller args come later
		}
	}
	if c := x.Uses - y.Uses; c != 0 {
		return c > 0 // smaller uses come later
	}
	// These comparisons are fairly arbitrary.
	// The goal here is stability in the face
	// of unrelated changes elsewhere in the compiler.
	if c := x.AuxInt - y.AuxInt; c != 0 {
		return c < 0
	}
	if cmp := x.Type.Compare(y.Type); cmp != types.CMPeq {
		return cmp == types.CMPlt
	}
	return x.ID < y.ID
}

// An edge represents a scheduling constraint that x must appear before y in the schedule.
type edge struct {
	x, y *ssa.Value
}

// minLeafSinkDistance is the minimum number of schedule positions a leaf
// must move for sinkLeaves to bother. Short sinks cannot relieve much
// register pressure, and issuing a leaf right at its use can cost latency
// that an eager schedule would have hidden by starting it early.
// A variable so that tests of small functions can lower it.
var minLeafSinkDistance = int32(8)

// Schedule the Values in each Block. After this phase returns, the
// order of b.Values matters and is the order in which those values
// will appear in the assembly output. For now it generates a
// reasonable valid schedule using a priority queue. TODO(khr):
// schedule smarter.
func schedule(f *ssa.Func) {
	// reusable priority queue
	priq := new(ValHeap)

	// "priority" for a value
	score := f.Cache.AllocInt8Slice(f.NumValues())
	defer f.Cache.FreeInt8Slice(score)

	// maps mem values to the next live memory value
	nextMem := f.Cache.AllocValueSlice(f.NumValues())
	defer f.Cache.FreeValueSlice(nextMem)

	// inBlockUses records whether a value is used in the block
	// in which it lives. (block control values don't count as uses.)
	inBlockUses := f.Cache.AllocBoolSlice(f.NumValues())
	defer f.Cache.FreeBoolSlice(inBlockUses)
	if f.Config.Optimize {
		for _, b := range f.Blocks {
			for _, v := range b.Values {
				for _, a := range v.Args {
					if a.Block == b {
						inBlockUses[a.ID] = true
					}
				}
			}
		}
	}
	priq.inBlockUses = inBlockUses

	for _, b := range f.Blocks {
		// Compute score. Larger numbers are scheduled closer to the end of the block.
		for _, v := range b.Values {
			switch {
			case v.Op.IsLoweredGetClosurePtr():
				// We also score GetLoweredClosurePtr as early as possible to ensure that the
				// context register is not stomped. GetLoweredClosurePtr should only appear
				// in the entry block where there are no phi functions, so there is no
				// conflict or ambiguity here.
				if b != f.Entry {
					f.Fatalf("LoweredGetClosurePtr appeared outside of entry block, b=%s", b.String())
				}
				score[v.ID] = ScorePhi
			case ssaop.OpcodeTable[v.Op].NilCheck:
				// Nil checks must come before loads from the same address.
				score[v.ID] = ScoreNilCheck
			case v.Op == ssaop.OpPhi:
				// We want all the phis first.
				score[v.ID] = ScorePhi
			case v.Op == ssaop.OpArgIntReg || v.Op == ssaop.OpArgFloatReg:
				// In-register args must be scheduled as early as possible to ensure that they
				// are not stomped (similar to the closure pointer above).
				// In particular, they need to come before regular OpArg operations because
				// of how regalloc places spill code (see regalloc.go:placeSpills:mustBeFirst).
				if b != f.Entry {
					f.Fatalf("%s appeared outside of entry block, b=%s", v.Op, b.String())
				}
				score[v.ID] = ScorePhi
			case v.Op == ssaop.OpArg || v.Op == ssaop.OpSP || v.Op == ssaop.OpSB:
				// We want all the args as early as possible, for better debugging.
				score[v.ID] = ScoreArg
			case v.Op == ssaop.OpInitMem:
				// Early, but after args. See debug.go:buildLocationLists
				score[v.ID] = ScoreInitMem
			case v.Type.IsMemory():
				// Schedule stores as early as possible. This tends to
				// reduce register pressure.
				score[v.ID] = ScoreMemory
			case v.Op == ssaop.OpSelect0 || v.Op == ssaop.OpSelect1 || v.Op == ssaop.OpSelectN:
				// Tuple selectors need to appear immediately after the instruction
				// that generates the tuple.
				score[v.ID] = ScoreReadTuple
			case v.HasFlagInput():
				// Schedule flag-reading ops earlier, to minimize the lifetime
				// of flag values.
				score[v.ID] = ScoreReadFlags
			case v.IsFlagOp():
				// Schedule flag register generation as late as possible.
				// This makes sure that we only have one live flags
				// value at a time.
				// Note that this case is after the case above, so values
				// which both read and generate flags are given ScoreReadFlags.
				score[v.ID] = ScoreFlags
			case (len(v.Args) == 1 &&
				v.Args[0].Op == ssaop.OpPhi &&
				v.Args[0].Uses > 1 &&
				len(b.Succs) == 1 &&
				b.Succs[0].B == v.Args[0].Block &&
				v.Args[0].Args[b.Succs[0].I] == v):
				// This is a value computing v++ (or similar) in a loop.
				// Try to schedule it later, so we issue all uses of v before the v++.
				// If we don't, then we need an additional move.
				// loop:
				//     p = (PHI v ...)
				//     ... ok other uses of p ...
				//     v = (ADDQconst [1] p)
				//     ... troublesome other uses of p ...
				//     goto loop
				// We want to allocate p and v to the same register so when we get to
				// the end of the block we don't have to move v back to p's register.
				// But we can only do that if v comes after all the other uses of p.
				// Any "troublesome" use means we have to reg-reg move either p or v
				// somewhere in the loop.
				score[v.ID] = ScoreInductionInc
			default:
				score[v.ID] = ScoreDefault
			}
		}
		for _, c := range b.ControlValues() {
			// Force the control values to be scheduled at the end,
			// unless they have other special priority.
			if c.Block != b || score[c.ID] < ScoreReadTuple {
				continue
			}
			if score[c.ID] == ScoreReadTuple {
				score[c.Args[0].ID] = ScoreControl
				continue
			}
			score[c.ID] = ScoreControl
		}
	}
	priq.score = score

	edges := make([]edge, 0, 64)

	// Scratch space for sinkLeaves, indexed by value ID.
	var leafGroup []*ssa.Value
	var schedPos, sinkTo []int32
	if f.Config.Optimize {
		leafGroup = f.Cache.AllocValueSlice(f.NumValues())
		defer f.Cache.FreeValueSlice(leafGroup)
		schedPos = f.Cache.AllocInt32Slice(f.NumValues())
		defer f.Cache.FreeInt32Slice(schedPos)
		sinkTo = f.Cache.AllocInt32Slice(f.NumValues())
		defer f.Cache.FreeInt32Slice(sinkTo)
	}

	// inEdges is the number of scheduling edges incoming from values that haven't been scheduled yet.
	// i.e. inEdges[y.ID] = |e in edges where e.y == y and e.x is not in the schedule yet|.
	inEdges := f.Cache.AllocInt32Slice(f.NumValues())
	defer f.Cache.FreeInt32Slice(inEdges)

	for _, b := range f.Blocks {
		edges = edges[:0]
		// Standard edges: from the argument of a value to that value.
		for _, v := range b.Values {
			if v.Op == ssaop.OpPhi {
				// If a value is used by a phi, it does not induce
				// a scheduling edge because that use is from the
				// previous iteration.
				continue
			}
			for _, a := range v.Args {
				if a.Block == b {
					edges = append(edges, edge{a, v})
				}
			}
		}

		// Find store chain for block.
		// Store chains for different blocks overwrite each other, so
		// the calculated store chain is good only for this block.
		for _, v := range b.Values {
			if v.Op != ssaop.OpPhi && v.Op != ssaop.OpInitMem && v.Type.IsMemory() {
				nextMem[v.MemoryArg().ID] = v
			}
		}

		// Add edges to enforce that any load must come before the following store.
		for _, v := range b.Values {
			if v.Op == ssaop.OpPhi || v.Type.IsMemory() {
				continue
			}
			w := v.MemoryArg()
			if w == nil {
				continue
			}
			if s := nextMem[w.ID]; s != nil && s.Block == b {
				edges = append(edges, edge{v, s})
			}
		}

		// Sort all the edges by source Value ID.
		slices.SortFunc(edges, func(a, b edge) int {
			return cmp.Compare(a.x.ID, b.x.ID)
		})
		// Compute inEdges for values in this block.
		for _, e := range edges {
			inEdges[e.y.ID]++
		}

		// Initialize priority queue with schedulable values.
		priq.a = priq.a[:0]
		for _, v := range b.Values {
			if inEdges[v.ID] == 0 {
				heap.Push(priq, v)
			}
		}

		// Produce the schedule. Pick the highest priority scheduleable value,
		// add it to the schedule, add any of its uses that are now scheduleable
		// to the queue, and repeat.
		nv := len(b.Values)
		b.Values = b.Values[:0]
		for priq.Len() > 0 {
			// Schedule the next schedulable value in priority order.
			v := heap.Pop(priq).(*ssa.Value)
			b.Values = append(b.Values, v)

			// Find all the scheduling edges out from this value.
			i := sort.Search(len(edges), func(i int) bool {
				return edges[i].x.ID >= v.ID
			})
			j := sort.Search(len(edges), func(i int) bool {
				return edges[i].x.ID > v.ID
			})
			// Decrement inEdges for each target of edges from v.
			for _, e := range edges[i:j] {
				inEdges[e.y.ID]--
				if inEdges[e.y.ID] == 0 {
					heap.Push(priq, e.y)
				}
			}
		}
		if len(b.Values) != nv {
			f.Fatalf("schedule does not include all values in block %s", b)
		}

		if f.Config.Optimize {
			sinkLeaves(b, edges, score, leafGroup, schedPos, sinkTo)
		}
	}

	// Remove SPanchored now that we've scheduled.
	// Also unlink nil checks now that ordering is assured
	// between the nil check and the uses of the nil-checked pointer.
	for _, b := range f.Blocks {
		for _, v := range b.Values {
			for i, a := range v.Args {
				for a.Op == ssaop.OpSPanchored || ssaop.OpcodeTable[a.Op].NilCheck {
					a = a.Args[0]
					v.SetArg(i, a)
				}
			}
		}
		for i, c := range b.ControlValues() {
			for c.Op == ssaop.OpSPanchored || ssaop.OpcodeTable[c.Op].NilCheck {
				c = c.Args[0]
				b.ReplaceControl(i, c)
			}
		}
	}
	for _, b := range f.Blocks {
		i := 0
		for _, v := range b.Values {
			if v.Op == ssaop.OpSPanchored {
				// Free this value
				if v.Uses != 0 {
					base.Fatalf("SPAnchored still has %d uses", v.Uses)
				}
				v.ResetArgs()
				f.FreeValue(v)
			} else {
				if ssaop.OpcodeTable[v.Op].NilCheck {
					if v.Uses != 0 {
						base.Fatalf("nilcheck still has %d uses", v.Uses)
					}
					// We can't delete the nil check, but we mark
					// it as having void type so regalloc won't
					// try to allocate a register for it.
					v.Type = types.TypeVoid
				}
				b.Values[i] = v
				i++
			}
		}
		b.TruncateValues(i)
	}

	f.Scheduled = true
}

// sinkLeaves improves b's schedule, in which edges holds the scheduling constraints.
// It sinks each leaf value down the schedule to immediately before the first
// value that must come after it.
//
// A leaf - a ScoreDefault value with no arguments in b - has no scheduling
// constraints above it, so the scheduler places it by heuristic priority
// alone, which can leave it arbitrarily far above its first use, making its
// live range needlessly long. (Source position is the dominant heuristic, and
// positions in different files compare by file index, so leaves inlined from
// another file sort as one clump.) Sinking each leaf to the first value that
// demands it - a use, or a store that must not precede it - establishes a
// simple invariant: no leaf is live for more than minLeafSinkDistance values
// before its first use in its block.
//
// A tuple-producing leaf such as a load-pair op moves as a unit with its
// selectors, which the scheduler placed immediately after it and which must
// remain there. An edge internal to such a group is no constraint on the
// group itself, so only edges leaving the group demand it.
//
// Sinking is safe because no edge enters a leaf's group from outside:
// a leaf has no arguments in b, a selector's only argument is its tuple, and
// members of a group never produce memory (a memory-producing value scores
// ScoreMemory, not ScoreDefault), so they are targets of no load-store edge.
// Moving a group down to its first demand thus preserves every edge.
// Nor can sinking separate some other tuple from its selectors, which must
// stay immediately after it: a group is never inserted just above a selector,
// because a selector is never a demand - it uses only its tuple, and
// load-store edges target the value that consumes the memory, which is the
// tuple or call itself, never one of its selectors.
func sinkLeaves(b *ssa.Block, edges []edge, score []int8, group []*ssa.Value, pos, sinkTo []int32) {
	// group, pos, and sinkTo are zeroed scratch space indexed by value ID.
	// Value IDs are unique across the function and all reads below are of
	// values in b, so entries written for other blocks are never observed
	// and the slices need no per-block clearing.

	// Identify leaves and group each tuple-producing leaf with its selectors.
	nleaf := 0
	for _, v := range b.Values {
		if score[v.ID] != ScoreDefault || v.Type.IsResults() {
			continue
		}
		leaf := true
		for _, a := range v.Args {
			if a.Block == b {
				leaf = false
				break
			}
		}
		if leaf {
			group[v.ID] = v
			nleaf++
		}
	}
	if nleaf == 0 {
		return
	}
	for _, v := range b.Values {
		if v.Op != ssaop.OpSelect0 && v.Op != ssaop.OpSelect1 {
			continue
		}
		// tightenTupleSelectors has ensured that a selector is unique
		// and lives in its tuple's block.
		if t := v.Args[0]; group[t.ID] != nil {
			group[v.ID] = t
		}
	}

	for i, v := range b.Values {
		pos[v.ID] = int32(i)
	}

	// Find each group's first demand: the earliest scheduled value that an
	// edge orders after the group. Zero means no demand; it is unambiguous,
	// since a demand always comes after the leaf it demands.
	sink := false
	for _, e := range edges {
		leader := group[e.x.ID]
		if leader == nil || group[e.y.ID] == leader {
			continue
		}
		if p := pos[e.y.ID]; sinkTo[leader.ID] == 0 || p < sinkTo[leader.ID] {
			sinkTo[leader.ID] = p
			sink = true
		}
	}
	if !sink {
		return
	}

	// Leave groups that would move less than minLeafSinkDistance alone.
	sink = false
	for _, v := range b.Values {
		if group[v.ID] != v || sinkTo[v.ID] == 0 {
			continue
		}
		if sinkTo[v.ID]-pos[v.ID] < minLeafSinkDistance {
			sinkTo[v.ID] = 0
		} else {
			sink = true
		}
	}
	if !sink {
		return
	}

	// Re-sort the schedule, keying each demanded group by its first demand
	// and everything else by its current position. Sorting stably slides
	// each group down to just above its demand: group members compare equal
	// to their demand and to each other, and stability keeps them in
	// schedule order, before the demand. Groups without a demand stay put;
	// so do their selectors, whose keys equal their positions.
	key := func(v *ssa.Value) int32 {
		if leader := group[v.ID]; leader != nil && sinkTo[leader.ID] != 0 {
			return sinkTo[leader.ID]
		}
		return pos[v.ID]
	}
	slices.SortStableFunc(b.Values, func(v, w *ssa.Value) int {
		return cmp.Compare(key(v), key(w))
	})
}

// storeOrder orders values with respect to stores. That is,
// if v transitively depends on store s, v is ordered after s,
// otherwise v is ordered before s.
// Specifically, values are ordered like
//
//	store1
//	NilCheck that depends on store1
//	other values that depends on store1
//	store2
//	NilCheck that depends on store2
//	other values that depends on store2
//	...
//
// The order of non-store and non-NilCheck values are undefined
// (not necessarily dependency order). This should be cheaper
// than a full scheduling as done above.
// Note that simple dependency order won't work: there is no
// dependency between NilChecks and values like IsNonNil.
// Auxiliary data structures are passed in as arguments, so
// that they can be allocated in the caller and be reused.
// This function takes care of reset them.
func storeOrder(values []*ssa.Value, sset *ssa.SparseSet, storeNumber []int32) []*ssa.Value {
	if len(values) == 0 {
		return values
	}

	f := values[0].Block.Func

	// find all stores

	// Members of values that are store values.
	// A constant bound allows this to be stack-allocated. 64 is
	// enough to cover almost every storeOrder call.
	stores := make([]*ssa.Value, 0, 64)
	hasNilCheck := false
	sset.Clear() // sset is the set of stores that are used in other values
	for _, v := range values {
		if v.Type.IsMemory() {
			stores = append(stores, v)
			if v.Op == ssaop.OpInitMem || v.Op == ssaop.OpPhi {
				continue
			}
			sset.Add(v.MemoryArg().ID) // record that v's memory arg is used
		}
		if v.Op == ssaop.OpNilCheck {
			hasNilCheck = true
		}
	}
	if len(stores) == 0 || !hasNilCheck && f.Pass.Name == "nilcheckelim" {
		// there is no store, the order does not matter
		return values
	}

	// find last store, which is the one that is not used by other stores
	var last *ssa.Value
	for _, v := range stores {
		if !sset.Contains(v.ID) {
			if last != nil {
				f.Fatalf("two stores live simultaneously: %v and %v", v, last)
			}
			last = v
		}
	}

	// We assign a store number to each value. Store number is the
	// index of the latest store that this value transitively depends.
	// The i-th store in the current block gets store number 3*i. A nil
	// check that depends on the i-th store gets store number 3*i+1.
	// Other values that depends on the i-th store gets store number 3*i+2.
	// Special case: 0 -- unassigned, 1 or 2 -- the latest store it depends
	// is in the previous block (or no store at all, e.g. value is Const).
	// First we assign the number to all stores by walking back the store chain,
	// then assign the number to other values in DFS order.
	count := make([]int32, 3*(len(stores)+1))
	sset.Clear() // reuse sparse set to ensure that a value is pushed to stack only once
	for n, w := len(stores), last; n > 0; n-- {
		storeNumber[w.ID] = int32(3 * n)
		count[3*n]++
		sset.Add(w.ID)
		if w.Op == ssaop.OpInitMem || w.Op == ssaop.OpPhi {
			if n != 1 {
				f.Fatalf("store order is wrong: there are stores before %v", w)
			}
			break
		}
		w = w.MemoryArg()
	}
	var stack []*ssa.Value
	for _, v := range values {
		if sset.Contains(v.ID) {
			// in sset means v is a store, or already pushed to stack, or already assigned a store number
			continue
		}
		stack = append(stack, v)
		sset.Add(v.ID)

		for len(stack) > 0 {
			w := stack[len(stack)-1]
			if storeNumber[w.ID] != 0 {
				stack = stack[:len(stack)-1]
				continue
			}
			if w.Op == ssaop.OpPhi {
				// Phi value doesn't depend on store in the current block.
				// Do this early to avoid dependency cycle.
				storeNumber[w.ID] = 2
				count[2]++
				stack = stack[:len(stack)-1]
				continue
			}

			max := int32(0) // latest store dependency
			argsdone := true
			for _, a := range w.Args {
				if a.Block != w.Block {
					continue
				}
				if !sset.Contains(a.ID) {
					stack = append(stack, a)
					sset.Add(a.ID)
					argsdone = false
					break
				}
				if storeNumber[a.ID]/3 > max {
					max = storeNumber[a.ID] / 3
				}
			}
			if !argsdone {
				continue
			}

			n := 3*max + 2
			if w.Op == ssaop.OpNilCheck {
				n = 3*max + 1
			}
			storeNumber[w.ID] = n
			count[n]++
			stack = stack[:len(stack)-1]
		}
	}

	// convert count to prefix sum of counts: count'[i] = sum_{j<=i} count[i]
	for i := range count {
		if i == 0 {
			continue
		}
		count[i] += count[i-1]
	}
	if count[len(count)-1] != int32(len(values)) {
		f.Fatalf("storeOrder: value is missing, total count = %d, values = %v", count[len(count)-1], values)
	}

	// place values in count-indexed bins, which are in the desired store order
	order := make([]*ssa.Value, len(values))
	for _, v := range values {
		s := storeNumber[v.ID]
		order[count[s-1]] = v
		count[s-1]++
	}

	// Order nil checks in source order. We want the first in source order to trigger.
	// If two are on the same line, we don't really care which happens first.
	// See issue 18169.
	if hasNilCheck {
		start := -1
		for i, v := range order {
			if v.Op == ssaop.OpNilCheck {
				if start == -1 {
					start = i
				}
			} else {
				if start != -1 {
					slices.SortFunc(order[start:i], valuePosCmp)
					start = -1
				}
			}
		}
		if start != -1 {
			slices.SortFunc(order[start:], valuePosCmp)
		}
	}

	return order
}

func valuePosCmp(a, b *ssa.Value) int {
	if a.Pos.Before(b.Pos) {
		return -1
	}
	if a.Pos.After(b.Pos) {
		return +1
	}
	return 0
}
