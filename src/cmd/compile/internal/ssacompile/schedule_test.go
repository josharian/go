// Copyright 2015 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ssacompile

import (
	"fmt"
	"testing"

	"cmd/compile/internal/ssa"
	"cmd/compile/internal/ssa/ssaop"
	"cmd/compile/internal/types"
)

func TestSchedule(t *testing.T) {
	c := testConfig(t)
	cases := []fun{
		c.Fun("entry",
			Bloc("entry",
				Valu("mem0", ssaop.OpInitMem, types.TypeMem, 0, nil),
				Valu("ptr", ssaop.OpConst64, c.config.Types.Int64, 0xABCD, nil),
				Valu("v", ssaop.OpConst64, c.config.Types.Int64, 12, nil),
				Valu("mem1", ssaop.OpStore, types.TypeMem, 0, c.config.Types.Int64, "ptr", "v", "mem0"),
				Valu("mem2", ssaop.OpStore, types.TypeMem, 0, c.config.Types.Int64, "ptr", "v", "mem1"),
				Valu("mem3", ssaop.OpStore, types.TypeMem, 0, c.config.Types.Int64, "ptr", "sum", "mem2"),
				Valu("l1", ssaop.OpLoad, c.config.Types.Int64, 0, nil, "ptr", "mem1"),
				Valu("l2", ssaop.OpLoad, c.config.Types.Int64, 0, nil, "ptr", "mem2"),
				Valu("sum", ssaop.OpAdd64, c.config.Types.Int64, 0, nil, "l1", "l2"),
				Goto("exit")),
			Bloc("exit",
				Exit("mem3"))),
	}
	for _, c := range cases {
		schedule(c.f)
		if !isSingleLiveMem(c.f) {
			t.Error("single-live-mem restriction not enforced by schedule for func:")
			ssa.PrintFunc(c.f)
		}
	}
}

func valueIndex(v *ssa.Value) int {
	for i, w := range v.Block.Values {
		if w == v {
			return i
		}
	}
	return -1
}

// negChain appends n values forming a dependency chain seeded by arg.
// The eager scheduler issues the chain as a unit, separating values that
// precede it from values that follow it by at least n positions.
func negChain(values []any, typ *types.Type, arg string, n int) []any {
	for i := range n {
		name := fmt.Sprintf("filler%d", i)
		values = append(values, Valu(name, ssaop.OpNeg64, typ, 0, nil, arg))
		arg = name
	}
	return values
}

func TestScheduleSinkLeaves(t *testing.T) {
	// Two leaf constants, each with one use beyond the sink distance
	// threshold. The eager schedule issues both constants, then the filler
	// chain, then the uses; sinking must place each constant immediately
	// before its use instead.
	c := testConfig(t)
	i64 := c.config.Types.Int64
	values := []any{
		Valu("mem", ssaop.OpInitMem, types.TypeMem, 0, nil),
		Valu("leaf", ssaop.OpConst64, i64, 1, nil),
		Valu("leaf2", ssaop.OpConst64, i64, 2, nil),
		Valu("seed", ssaop.OpConst64, i64, 3, nil),
	}
	values = negChain(values, i64, "seed", int(minLeafSinkDistance))
	values = append(values,
		Valu("use", ssaop.OpNeg64, i64, 0, nil, "leaf"),
		Valu("use2", ssaop.OpNeg64, i64, 0, nil, "leaf2"),
		Goto("exit"))
	fun := c.Fun("entry",
		Bloc("entry", values...),
		Bloc("exit",
			Exit("mem")))
	schedule(fun.f)
	for _, pair := range [][2]string{{"leaf", "use"}, {"leaf2", "use2"}} {
		leaf, use := fun.values[pair[0]], fun.values[pair[1]]
		if i, j := valueIndex(leaf), valueIndex(use); i+1 != j {
			t.Errorf("%s not immediately before its first use: %s at %d, %s at %d", pair[0], pair[0], i, pair[1], j)
		}
	}
}

func TestScheduleKeepShortLeafLead(t *testing.T) {
	// Like TestScheduleSinkLeaves, but with the first use within the sink
	// distance threshold: the leaves stay where the eager schedule put
	// them, ahead of the filler chain.
	c := testConfig(t)
	i64 := c.config.Types.Int64
	values := []any{
		Valu("mem", ssaop.OpInitMem, types.TypeMem, 0, nil),
		Valu("leaf", ssaop.OpConst64, i64, 1, nil),
		Valu("leaf2", ssaop.OpConst64, i64, 2, nil),
		Valu("seed", ssaop.OpConst64, i64, 3, nil),
	}
	values = negChain(values, i64, "seed", int(minLeafSinkDistance)-4)
	values = append(values,
		Valu("use", ssaop.OpNeg64, i64, 0, nil, "leaf"),
		Valu("use2", ssaop.OpNeg64, i64, 0, nil, "leaf2"),
		Goto("exit"))
	fun := c.Fun("entry",
		Bloc("entry", values...),
		Bloc("exit",
			Exit("mem")))
	schedule(fun.f)
	if i, j := valueIndex(fun.values["leaf"]), valueIndex(fun.values["use"]); i+1 == j {
		t.Errorf("leaf sunk to its use despite the distance threshold: leaf at %d, use at %d", i, j)
	}
}

func TestScheduleSinkLeafTuple(t *testing.T) {
	c := testConfig(t)
	u64 := c.config.Types.UInt64
	body := []any{
		Valu("tuple", ssaop.OpAdd64carry, types.NewTuple(u64, u64), 0, nil, "x", "y", "carry"),
		Valu("sel0", ssaop.OpSelect0, u64, 0, nil, "tuple"),
		Valu("sel1", ssaop.OpSelect1, u64, 0, nil, "tuple"),
		Valu("seed", ssaop.OpNeg64, u64, 0, nil, "x"),
	}
	body = negChain(body, u64, "seed", int(minLeafSinkDistance))
	body = append(body,
		Valu("use0", ssaop.OpNeg64, u64, 0, nil, "sel0"),
		Valu("use1", ssaop.OpNeg64, u64, 0, nil, "sel1"),
		Valu("sum", ssaop.OpAdd64, u64, 0, nil, "use0", "use1"),
		Goto("exit"))
	fun := c.Fun("entry",
		Bloc("entry",
			Valu("mem", ssaop.OpInitMem, types.TypeMem, 0, nil),
			Valu("x", ssaop.OpConst64, u64, 1, nil),
			Valu("y", ssaop.OpConst64, u64, 2, nil),
			Valu("carry", ssaop.OpConst64, u64, 0, nil),
			Goto("body")),
		Bloc("body", body...),
		Bloc("exit",
			Exit("mem")))
	schedule(fun.f)

	tuple := valueIndex(fun.values["tuple"])
	sel0 := valueIndex(fun.values["sel0"])
	sel1 := valueIndex(fun.values["sel1"])
	use := min(valueIndex(fun.values["use0"]), valueIndex(fun.values["use1"]))
	if tuple+1 != sel0 || sel0+1 != sel1 || sel1+1 != use {
		t.Errorf("tuple group not immediately before its first use: tuple at %d, selectors at %d and %d, use at %d", tuple, sel0, sel1, use)
	}
}

func TestScheduleSinkLeafBeforeStore(t *testing.T) {
	// The load is issued first (most args and uses among ready values) and
	// its first use lies beyond the store that overwrites its memory, past
	// the sink distance threshold. Sinking must stop at the store.
	c := testConfig(t)
	i64 := c.config.Types.Int64
	body := []any{
		Valu("load", ssaop.OpLoad, i64, 0, nil, "ptr", "mem"),
	}
	// A chain of two-argument values: they are ready at entry and outrank
	// the load's uses in the eager schedule, so the store, whose value is
	// the end of the chain, lands well below the load.
	arg := "p1"
	for i := range int(minLeafSinkDistance) {
		name := fmt.Sprintf("filler%d", i)
		body = append(body, Valu(name, ssaop.OpAdd64, i64, 0, nil, arg, arg))
		arg = name
	}
	body = append(body,
		Valu("store", ssaop.OpStore, types.TypeMem, 0, i64, "ptr", arg, "mem"),
		Valu("use", ssaop.OpNeg64, i64, 0, nil, "load"),
		Valu("useB", ssaop.OpNeg64, i64, 0, nil, "load"),
		Valu("store2", ssaop.OpStore, types.TypeMem, 0, i64, "ptr", "use", "store"),
		Goto("exit"))
	fun := c.Fun("entry",
		Bloc("entry",
			Valu("mem", ssaop.OpInitMem, types.TypeMem, 0, nil),
			Valu("ptr", ssaop.OpConst64, i64, 0xABCD, nil),
			Valu("p1", ssaop.OpConst64, i64, 12, nil),
			Goto("body")),
		Bloc("body", body...),
		Bloc("exit",
			Exit("store2")))
	schedule(fun.f)

	load, store, use := valueIndex(fun.values["load"]), valueIndex(fun.values["store"]), valueIndex(fun.values["use"])
	if load+1 != store || store >= use {
		t.Errorf("load not immediately before following store: load at %d, store at %d, use at %d", load, store, use)
	}
}

func isSingleLiveMem(f *ssa.Func) bool {
	for _, b := range f.Blocks {
		var liveMem *ssa.Value
		for _, v := range b.Values {
			for _, w := range v.Args {
				if w.Type.IsMemory() {
					if liveMem == nil {
						liveMem = w
						continue
					}
					if w != liveMem {
						return false
					}
				}
			}
			if v.Type.IsMemory() {
				liveMem = v
			}
		}
	}
	return true
}

func TestStoreOrder(t *testing.T) {
	// In the function below, v2 depends on v3 and v4, v4 depends on v3, and v3 depends on store v5.
	// storeOrder did not handle this case correctly.
	c := testConfig(t)
	fun := c.Fun("entry",
		Bloc("entry",
			Valu("mem0", ssaop.OpInitMem, types.TypeMem, 0, nil),
			Valu("a", ssaop.OpAdd64, c.config.Types.Int64, 0, nil, "b", "c"),                        // v2
			Valu("b", ssaop.OpLoad, c.config.Types.Int64, 0, nil, "ptr", "mem1"),                    // v3
			Valu("c", ssaop.OpNeg64, c.config.Types.Int64, 0, nil, "b"),                             // v4
			Valu("mem1", ssaop.OpStore, types.TypeMem, 0, c.config.Types.Int64, "ptr", "v", "mem0"), // v5
			Valu("mem2", ssaop.OpStore, types.TypeMem, 0, c.config.Types.Int64, "ptr", "a", "mem1"),
			Valu("ptr", ssaop.OpConst64, c.config.Types.Int64, 0xABCD, nil),
			Valu("v", ssaop.OpConst64, c.config.Types.Int64, 12, nil),
			Goto("exit")),
		Bloc("exit",
			Exit("mem2")))

	CheckFunc(fun.f)
	order := storeOrder(fun.f.Blocks[0].Values, fun.f.NewSparseSet(fun.f.NumValues()), make([]int32, fun.f.NumValues()))

	// check that v2, v3, v4 is sorted after v5
	var ai, bi, ci, si int
	for i, v := range order {
		switch v.ID {
		case 2:
			ai = i
		case 3:
			bi = i
		case 4:
			ci = i
		case 5:
			si = i
		}
	}
	if ai < si || bi < si || ci < si {
		t.Logf("Func: %s", fun.f)
		t.Errorf("store order is wrong: got %v, want v2 v3 v4 after v5", order)
	}
}

func TestCarryChainOrder(t *testing.T) {
	// In the function below, there are two carry chains that have no dependencies on each other,
	// one is A1 -> A1carry -> A1Carryvalue, the other is A2 -> A2carry -> A2Carryvalue. If they
	// are not scheduled properly, the carry will be clobbered, causing the carry to be regenerated.
	c := testConfigARM64(t)
	fun := c.Fun("entry",
		Bloc("entry",
			Valu("mem0", ssaop.OpInitMem, types.TypeMem, 0, nil),
			Valu("x", ssaop.OpARM64MOVDconst, c.config.Types.UInt64, 5, nil),
			Valu("y", ssaop.OpARM64MOVDconst, c.config.Types.UInt64, 6, nil),
			Valu("z", ssaop.OpARM64MOVDconst, c.config.Types.UInt64, 7, nil),
			Valu("A1", ssaop.OpARM64ADDSflags, types.NewTuple(c.config.Types.UInt64, types.TypeFlags), 0, nil, "x", "z"), // x+z, set flags
			Valu("A1carry", ssaop.OpSelect1, types.TypeFlags, 0, nil, "A1"),
			Valu("A2", ssaop.OpARM64ADDSflags, types.NewTuple(c.config.Types.UInt64, types.TypeFlags), 0, nil, "y", "z"), // y+z, set flags
			Valu("A2carry", ssaop.OpSelect1, types.TypeFlags, 0, nil, "A2"),
			Valu("A1value", ssaop.OpSelect0, c.config.Types.UInt64, 0, nil, "A1"),
			Valu("A1Carryvalue", ssaop.OpARM64ADCzerocarry, c.config.Types.UInt64, 0, nil, "A1carry"), // 0+0+A1carry
			Valu("A2value", ssaop.OpSelect0, c.config.Types.UInt64, 0, nil, "A2"),
			Valu("A2Carryvalue", ssaop.OpARM64ADCzerocarry, c.config.Types.UInt64, 0, nil, "A2carry"), // 0+0+A2carry
			Valu("ValueSum", ssaop.OpARM64ADD, c.config.Types.UInt64, 0, nil, "A1value", "A2value"),
			Valu("CarrySum", ssaop.OpARM64ADD, c.config.Types.UInt64, 0, nil, "A1Carryvalue", "A2Carryvalue"),
			Valu("Sum", ssaop.OpARM64AND, c.config.Types.UInt64, 0, nil, "ValueSum", "CarrySum"),
			Goto("exit")),
		Bloc("exit",
			Exit("mem0")),
	)

	CheckFunc(fun.f)
	schedule(fun.f)

	// The expected order is A1 < A1carry < A1Carryvalue < A2 < A2carry < A2Carryvalue.
	// There is no dependency between the two carry chains, so it doesn't matter which
	// comes first and which comes after, but the unsorted position of A1 is before A2,
	// so A1Carryvalue < A2.
	var ai, bi, ci, di, ei, fi int
	for i, v := range fun.f.Blocks[0].Values {
		switch {
		case fun.values["A1"] == v:
			ai = i
		case fun.values["A1carry"] == v:
			bi = i
		case fun.values["A1Carryvalue"] == v:
			ci = i
		case fun.values["A2"] == v:
			di = i
		case fun.values["A2carry"] == v:
			ei = i
		case fun.values["A2Carryvalue"] == v:
			fi = i
		}
	}
	if !(ai < bi && bi < ci && ci < di && di < ei && ei < fi) {
		t.Logf("Func: %s", fun.f)
		t.Errorf("carry chain order is wrong: got %v, want V%d after V%d after V%d after V%d after V%d after V%d,",
			fun.f.Blocks[0], fun.values["A1"].ID, fun.values["A1carry"].ID, fun.values["A1Carryvalue"].ID,
			fun.values["A2"].ID, fun.values["A2carry"].ID, fun.values["A2Carryvalue"].ID)
	}
}
