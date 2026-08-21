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

// An edge represents a scheduling constraint that x must appear before y.
type edge struct {
	x, y *ssa.Value
}

// leafPressure is reusable scratch space for the pressure profile of a block.
type leafPressure struct {
	uses     []int32
	lastUse  []int32
	seen     []bool
	liveIn   []*ssa.Value
	over     [2][]int32
	capacity [2]int32
}

func (p *leafPressure) alloc(f *ssa.Func) {
	n := f.NumValues()
	p.uses = f.Cache.AllocInt32Slice(n)
	p.lastUse = f.Cache.AllocInt32Slice(n)
	p.seen = f.Cache.AllocBoolSlice(n)
	p.liveIn = f.Cache.AllocValueSlice(n)[:0]
	for class := range p.over {
		p.over[class] = f.Cache.AllocInt32Slice(n + 2)
	}
	p.capacity[0] = int32(countRegs(f.Config.GpRegMask))
	p.capacity[1] = int32(countRegs(f.Config.FpRegMask))
}

func (p *leafPressure) free(f *ssa.Func) {
	f.Cache.FreeInt32Slice(p.uses)
	f.Cache.FreeInt32Slice(p.lastUse)
	f.Cache.FreeBoolSlice(p.seen)
	f.Cache.FreeValueSlice(p.liveIn[:f.NumValues()])
	for class := range p.over {
		f.Cache.FreeInt32Slice(p.over[class])
	}
}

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
	var pressure leafPressure
	if f.Config.Optimize {
		leafGroup = f.Cache.AllocValueSlice(f.NumValues())
		defer f.Cache.FreeValueSlice(leafGroup)
		schedPos = f.Cache.AllocInt32Slice(f.NumValues())
		defer f.Cache.FreeInt32Slice(schedPos)
		sinkTo = f.Cache.AllocInt32Slice(f.NumValues())
		defer f.Cache.FreeInt32Slice(sinkTo)
		pressure.alloc(f)
		defer pressure.free(f)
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
			sinkLeaves(b, edges, score, leafGroup, schedPos, sinkTo, &pressure)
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

// sinkLeaves shortens the live ranges of freely floating values in b's
// finished schedule. A leaf is a ScoreDefault value with no arguments in b.
// Its in-block arguments would be its only standard incoming edges, and
// ScoreDefault excludes memory values targeted by load-store edges, so it has
// no incoming scheduling edge. Moving it down to its first outgoing edge thus
// preserves every scheduling constraint. That edge is normally a use, but may
// instead be a store that a load must precede.
//
// A tuple-producing leaf moves as a group with its selectors, which must stay
// immediately after it. An edge within the group does not demand the group;
// only the first edge leaving it does. Rematerializeable leaves are ignored,
// because regalloc recreates them at each use regardless of their schedule.
// A leaf moves only if its live range crosses a boundary where its register
// class is at capacity, or a call. The move must not extend an operand's live
// range to the demand.
func sinkLeaves(b *ssa.Block, edges []edge, score []int8, group []*ssa.Value, pos, sinkTo []int32, pressure *leafPressure) {
	// group, pos, and sinkTo are zeroed scratch space indexed by value ID.
	// Value IDs are unique within the function, and entries are only read for
	// values in b, so entries left by other blocks cannot be observed.

	// Identify leaves and group tuple-producing leaves with their selectors.
	nleaf := 0
	for _, v := range b.Values {
		if score[v.ID] != ScoreDefault || v.Type.IsResults() || v.Rematerializeable() {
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
		// tightenTupleSelectors has made selectors unique and colocated.
		if t := v.Args[0]; group[t.ID] != nil {
			group[v.ID] = t
		}
	}

	for i, v := range b.Values {
		pos[v.ID] = int32(i)
	}

	// Find each group's first external demand. Zero means no demand and is
	// unambiguous, because a demand always follows the leaf it demands.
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

	// Keep groups whose eager placement does not cause register pressure.
	// Also keep a group if moving it would lengthen an operand's live range.
	over := pressure.profile(b)
	sink = false
	for _, v := range b.Values {
		if group[v.ID] != v || sinkTo[v.ID] == 0 {
			continue
		}
		demand := sinkTo[v.ID]
		class := regClass(v)
		if over[class][demand-1] == over[class][pos[v.ID]] {
			sinkTo[v.ID] = 0
			continue
		}
		for _, a := range v.Args {
			if pressureReg(a) && pressure.uses[a.ID] == a.Uses && pressure.lastUse[a.ID] < demand {
				sinkTo[v.ID] = 0
				break
			}
		}
		if sinkTo[v.ID] == 0 {
			continue
		}
		sink = true
	}
	if !sink {
		return
	}

	// Give each demanded group the position of its first demand as a stable
	// sort key. This slides the group immediately above that demand without
	// changing the relative order of any other values.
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

// profile returns cumulative counts of register-pressure boundaries in b.
// Boundary k is over capacity when at least every register in its class is
// live across it, or when it is immediately above a call.
func (p *leafPressure) profile(b *ssa.Block) [2][]int32 {
	n := int32(len(b.Values))
	for class := range p.over {
		clear(p.over[class][:n+2])
	}

	// Count in-block reads and find their last positions.
	for _, v := range b.Values {
		p.uses[v.ID] = 0
	}
	for i, v := range b.Values {
		if v.Op == ssaop.OpPhi {
			continue
		}
		for _, a := range v.Args {
			if a.Block != b {
				if !pressureReg(a) {
					continue
				}
				if !p.seen[a.ID] {
					p.seen[a.ID] = true
					p.uses[a.ID] = 0
					p.liveIn = append(p.liveIn, a)
				}
			}
			p.uses[a.ID]++
			p.lastUse[a.ID] = int32(i)
		}
	}
	for _, c := range b.ControlValues() {
		if c.Block != b && pressureReg(c) && !p.seen[c.ID] {
			p.seen[c.ID] = true
			p.uses[c.ID] = 0
			p.liveIn = append(p.liveIn, c)
		}
	}

	// Record live ranges as boundary deltas. Values read outside b stay live
	// through its final boundary.
	for i, v := range b.Values {
		if !pressureReg(v) {
			continue
		}
		last := int32(i)
		if p.uses[v.ID] > 0 {
			last = p.lastUse[v.ID]
		}
		if p.uses[v.ID] < v.Uses {
			last = n
		}
		class := regClass(v)
		p.over[class][i+1]++
		p.over[class][last+1]--
	}
	for _, v := range p.liveIn {
		last := p.lastUse[v.ID]
		if p.uses[v.ID] < v.Uses {
			last = n
		}
		class := regClass(v)
		p.over[class][0]++
		p.over[class][last+1]--
		p.seen[v.ID] = false
	}
	p.liveIn = p.liveIn[:0]

	// Convert the deltas to cumulative counts of over-capacity boundaries.
	for class := range p.over {
		live, count := int32(0), int32(0)
		for k := range p.over[class][:n+2] {
			live += p.over[class][k]
			if live >= p.capacity[class] || k < int(n) && ssaop.OpcodeTable[b.Values[k].Op].Call {
				count++
			}
			p.over[class][k] = count
		}
	}
	return p.over
}

// pressureReg reports whether v occupies an allocatable register across its
// live range.
func pressureReg(v *ssa.Value) bool {
	return v.NeedRegister() && !v.Type.IsResults() && !v.Rematerializeable() &&
		v.Op != ssaop.OpArg && v.Op != ssaop.OpSPanchored &&
		!ssaop.OpcodeTable[v.Op].FixedReg
}

// regClass returns 0 for general-purpose registers and 1 for floating-point
// and SIMD registers.
func regClass(v *ssa.Value) int {
	t := v.Type
	if t.IsTuple() {
		t = t.FieldType(0)
	}
	if t.IsFloat() || t.IsSIMD() || t == types.TypeInt128 {
		return 1
	}
	return 0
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
