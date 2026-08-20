// Copyright 2015 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ssacompile

import (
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

func TestScheduleLeavesAtFirstUse(t *testing.T) {
	c := testConfig(t)
	fun := c.Fun("entry",
		Bloc("entry",
			Valu("mem", ssaop.OpInitMem, types.TypeMem, 0, nil),
			Valu("leaf0", ssaop.OpConst64, c.config.Types.Int64, 1, nil),
			Valu("leaf1", ssaop.OpConst64, c.config.Types.Int64, 2, nil),
			Valu("seed", ssaop.OpConst64, c.config.Types.Int64, 3, nil),
			Valu("filler0", ssaop.OpNeg64, c.config.Types.Int64, 0, nil, "seed"),
			Valu("filler1", ssaop.OpNeg64, c.config.Types.Int64, 0, nil, "filler0"),
			Valu("filler2", ssaop.OpNeg64, c.config.Types.Int64, 0, nil, "filler1"),
			Valu("filler3", ssaop.OpNeg64, c.config.Types.Int64, 0, nil, "filler2"),
			Valu("filler4", ssaop.OpNeg64, c.config.Types.Int64, 0, nil, "filler3"),
			Valu("filler5", ssaop.OpNeg64, c.config.Types.Int64, 0, nil, "filler4"),
			Valu("use", ssaop.OpAdd64, c.config.Types.Int64, 0, nil, "leaf1", "leaf0"),
			Valu("next", ssaop.OpNeg64, c.config.Types.Int64, 0, nil, "use"),
			Goto("exit")),
		Bloc("exit",
			Exit("mem")))
	schedule(fun.f)
	leaf0 := valueIndex(fun.values["leaf0"])
	leaf1 := valueIndex(fun.values["leaf1"])
	use := valueIndex(fun.values["use"])
	next := valueIndex(fun.values["next"])
	if min(leaf0, leaf1) != use-2 || max(leaf0, leaf1) != use-1 {
		t.Errorf("leaves not immediately before use: leaf0 at %d, leaf1 at %d, use at %d", leaf0, leaf1, use)
	}
	if use >= next {
		t.Errorf("consumer not scheduled before its use: use at %d, next at %d", use, next)
	}
}

func TestScheduleLeavesKeepShortLead(t *testing.T) {
	c := testConfig(t)
	i64 := c.config.Types.Int64
	fun := c.Fun("entry",
		Bloc("entry",
			Valu("mem", ssaop.OpInitMem, types.TypeMem, 0, nil),
			Valu("leaf", ssaop.OpConst64, i64, 1, nil),
			Valu("seed", ssaop.OpConst64, i64, 2, nil),
			Valu("filler0", ssaop.OpNeg64, i64, 0, nil, "seed"),
			Valu("filler1", ssaop.OpNeg64, i64, 0, nil, "filler0"),
			Valu("use", ssaop.OpNeg64, i64, 0, nil, "leaf"),
			Goto("exit")),
		Bloc("exit",
			Exit("mem")))
	schedule(fun.f)
	leaf, use := valueIndex(fun.values["leaf"]), valueIndex(fun.values["use"])
	if leaf >= use || leaf+1 == use {
		t.Errorf("short-lived leaf moved: leaf at %d, use at %d", leaf, use)
	}
}

func TestScheduleSinkLeafTuple(t *testing.T) {
	c := testConfig(t)
	u64 := c.config.Types.UInt64
	fun := c.Fun("entry",
		Bloc("entry",
			Valu("mem", ssaop.OpInitMem, types.TypeMem, 0, nil),
			Valu("x", ssaop.OpConst64, u64, 1, nil),
			Valu("y", ssaop.OpConst64, u64, 2, nil),
			Valu("carry", ssaop.OpConst64, u64, 0, nil),
			Goto("body")),
		Bloc("body",
			Valu("tuple", ssaop.OpAdd64carry, types.NewTuple(u64, u64), 0, nil, "x", "y", "carry"),
			Valu("sel0", ssaop.OpSelect0, u64, 0, nil, "tuple"),
			Valu("sel1", ssaop.OpSelect1, u64, 0, nil, "tuple"),
			Valu("seed", ssaop.OpNeg64, u64, 0, nil, "x"),
			Valu("filler0", ssaop.OpNeg64, u64, 0, nil, "seed"),
			Valu("filler1", ssaop.OpNeg64, u64, 0, nil, "filler0"),
			Valu("filler2", ssaop.OpNeg64, u64, 0, nil, "filler1"),
			Valu("filler3", ssaop.OpNeg64, u64, 0, nil, "filler2"),
			Valu("filler4", ssaop.OpNeg64, u64, 0, nil, "filler3"),
			Valu("filler5", ssaop.OpNeg64, u64, 0, nil, "filler4"),
			Valu("filler6", ssaop.OpNeg64, u64, 0, nil, "filler5"),
			Valu("filler7", ssaop.OpNeg64, u64, 0, nil, "filler6"),
			Valu("filler8", ssaop.OpNeg64, u64, 0, nil, "filler7"),
			Valu("filler9", ssaop.OpNeg64, u64, 0, nil, "filler8"),
			Valu("filler10", ssaop.OpNeg64, u64, 0, nil, "filler9"),
			Valu("filler11", ssaop.OpNeg64, u64, 0, nil, "filler10"),
			Valu("filler12", ssaop.OpNeg64, u64, 0, nil, "filler11"),
			Valu("use0", ssaop.OpNeg64, u64, 0, nil, "sel0"),
			Valu("use1", ssaop.OpNeg64, u64, 0, nil, "sel1"),
			Valu("sum", ssaop.OpAdd64, u64, 0, nil, "use0", "use1"),
			Goto("exit")),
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
	c := testConfig(t)
	i64 := c.config.Types.Int64
	fun := c.Fun("entry",
		Bloc("entry",
			Valu("mem", ssaop.OpInitMem, types.TypeMem, 0, nil),
			Valu("ptr", ssaop.OpConst64, i64, 0xABCD, nil),
			Valu("value", ssaop.OpConst64, i64, 12, nil),
			Goto("body")),
		Bloc("body",
			Valu("load", ssaop.OpLoad, i64, 0, nil, "ptr", "mem"),
			Valu("store", ssaop.OpStore, types.TypeMem, 0, i64, "ptr", "value", "mem"),
			Valu("use", ssaop.OpNeg64, i64, 0, nil, "load"),
			Valu("store2", ssaop.OpStore, types.TypeMem, 0, i64, "ptr", "use", "store"),
			Goto("exit")),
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
