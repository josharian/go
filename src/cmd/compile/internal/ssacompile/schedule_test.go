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

func TestScheduleSinkLeaves(t *testing.T) {
	// More live leaves than registers make the eager schedule spill.
	c := testConfig(t)
	i64 := c.config.Types.Int64
	nleaf := countRegs(c.config.GpRegMask) + 2
	values := []any{
		Valu("mem", ssaop.OpInitMem, types.TypeMem, 0, nil),
		Valu("seed", ssaop.OpConst64, i64, -1, nil),
	}
	values = addLeaves(values, ssaop.OpConst64, i64, nleaf)
	values = negChain(values, i64, "seed", 8)
	values = addUses(values, i64, nleaf)
	values = append(values, Goto("exit"))
	fun := c.Fun("entry",
		Bloc("entry", values...),
		Bloc("exit",
			Exit("mem")))
	schedule(fun.f)
	for i := range nleaf {
		leaf, use := fun.values[leafName(i)], fun.values[useName(i)]
		if li, ui := valueIndex(leaf), valueIndex(use); li+1 != ui {
			t.Errorf("%s not immediately before its first use: leaf at %d, use at %d", leafName(i), li, ui)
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
func negChain(values []any, typ *types.Type, arg string, n int) []any {
	for i := range n {
		name := fmt.Sprintf("filler%d", i)
		values = append(values, Valu(name, ssaop.OpNeg64, typ, 0, nil, arg))
		arg = name
	}
	return values
}

func leafName(i int) string { return fmt.Sprintf("leaf%d", i) }
func useName(i int) string  { return fmt.Sprintf("use%d", i) }

func addLeaves(values []any, op ssaop.Op, typ *types.Type, n int) []any {
	for i := range n {
		values = append(values, Valu(leafName(i), op, typ, int64(i+1), nil))
	}
	return values
}

func addUses(values []any, typ *types.Type, n int) []any {
	for i := range n {
		values = append(values, Valu(useName(i), ssaop.OpNeg64, typ, 0, nil, leafName(i)))
	}
	return values
}

func TestScheduleKeepLeavesWithinCapacity(t *testing.T) {
	c := testConfig(t)
	i64 := c.config.Types.Int64
	nleaf := 3
	values := []any{
		Valu("mem", ssaop.OpInitMem, types.TypeMem, 0, nil),
		Valu("seed", ssaop.OpConst64, i64, -1, nil),
	}
	values = addLeaves(values, ssaop.OpConst64, i64, nleaf)
	values = negChain(values, i64, "seed", 64)
	values = addUses(values, i64, nleaf)
	values = append(values, Goto("exit"))
	fun := c.Fun("entry",
		Bloc("entry", values...),
		Bloc("exit",
			Exit("mem")))
	schedule(fun.f)
	for i := range nleaf {
		leaf, use := valueIndex(fun.values[leafName(i)]), valueIndex(fun.values[useName(i)])
		if leaf+1 == use {
			t.Errorf("%s sunk despite free registers: leaf at %d, use at %d", leafName(i), leaf, use)
		}
	}
}

func TestScheduleSinkLeafPastCall(t *testing.T) {
	c := testConfig(t)
	i64 := c.config.Types.Int64
	body := []any{
		Valu("leaf", ssaop.OpNeg64, i64, 0, nil, "x"),
		Valu("seed", ssaop.OpNeg64, i64, 0, nil, "x"),
	}
	body = negChain(body, i64, "seed", 8)
	body = append(body,
		Valu("call", ssaop.OpStaticCall, types.TypeMem, 0, AuxCallLSym("_"), "filler7", "mem"),
		Valu("use", ssaop.OpNeg64, i64, 0, nil, "leaf"),
		Valu("keepx", ssaop.OpNeg64, i64, 0, nil, "x"),
		Valu("store", ssaop.OpStore, types.TypeMem, 0, i64, "ptr", "use", "call"),
		Goto("exit"))
	fun := c.Fun("entry",
		Bloc("entry",
			Valu("mem", ssaop.OpInitMem, types.TypeMem, 0, nil),
			Valu("x", ssaop.OpConst64, i64, 1, nil),
			Valu("ptr", ssaop.OpConst64, i64, 0xABCD, nil),
			Goto("body")),
		Bloc("body", body...),
		Bloc("exit",
			Exit("store")))
	schedule(fun.f)
	leaf, call, use := valueIndex(fun.values["leaf"]), valueIndex(fun.values["call"]), valueIndex(fun.values["use"])
	if !(call < leaf && leaf+1 == use) {
		t.Errorf("leaf did not sink past call: call at %d, leaf at %d, use at %d", call, leaf, use)
	}
}

func TestScheduleKeepLeafWithDyingOperands(t *testing.T) {
	c := testConfig(t)
	i64 := c.config.Types.Int64
	body := []any{
		Valu("leaf", ssaop.OpAdd64, i64, 0, nil, "x", "y"),
		Valu("seed", ssaop.OpNeg64, i64, 0, nil, "x"),
	}
	body = negChain(body, i64, "seed", 8)
	body = append(body,
		Valu("call", ssaop.OpStaticCall, types.TypeMem, 0, AuxCallLSym("_"), "filler7", "mem"),
		Valu("use", ssaop.OpNeg64, i64, 0, nil, "leaf"),
		Valu("store", ssaop.OpStore, types.TypeMem, 0, i64, "ptr", "use", "call"),
		Goto("exit"))
	fun := c.Fun("entry",
		Bloc("entry",
			Valu("mem", ssaop.OpInitMem, types.TypeMem, 0, nil),
			Valu("x", ssaop.OpConst64, i64, 1, nil),
			Valu("y", ssaop.OpConst64, i64, 2, nil),
			Valu("ptr", ssaop.OpConst64, i64, 0xABCD, nil),
			Goto("body")),
		Bloc("body", body...),
		Bloc("exit",
			Exit("store")))
	schedule(fun.f)
	leaf, call := valueIndex(fun.values["leaf"]), valueIndex(fun.values["call"])
	if leaf > call {
		t.Errorf("leaf with dying operands sunk past call: leaf at %d, call at %d", leaf, call)
	}
}

func TestScheduleSinkLeafTuple(t *testing.T) {
	c := testConfig(t)
	u64 := c.config.Types.UInt64
	npad := countRegs(c.config.GpRegMask) + 2
	body := []any{
		Valu("tuple", ssaop.OpAdd64carry, types.NewTuple(u64, u64), 0, nil, "x", "y", "carry"),
		Valu("sel0", ssaop.OpSelect0, u64, 0, nil, "tuple"),
		Valu("sel1", ssaop.OpSelect1, u64, 0, nil, "tuple"),
	}
	for i := range npad {
		body = append(body, Valu(fmt.Sprintf("pad%d", i), ssaop.OpNeg64, u64, 0, nil, "x"))
	}
	body = append(body, Valu("seed", ssaop.OpNeg64, u64, 0, nil, "y"))
	body = negChain(body, u64, "seed", 8)
	body = append(body,
		Valu("use0", ssaop.OpNeg64, u64, 0, nil, "sel0"),
		Valu("use1", ssaop.OpNeg64, u64, 0, nil, "sel1"),
		Valu("sum", ssaop.OpAdd64, u64, 0, nil, "use0", "use1"),
		Valu("keep", ssaop.OpAdd64, u64, 0, nil, "x", "carry"),
		Valu("keepy", ssaop.OpNeg64, u64, 0, nil, "y"))
	for i := range npad {
		body = append(body, Valu(fmt.Sprintf("paduse%d", i), ssaop.OpNeg64, u64, 0, nil, fmt.Sprintf("pad%d", i)))
	}
	body = append(body, Goto("exit"))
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
	c := testConfig(t)
	i64 := c.config.Types.Int64
	npad := countRegs(c.config.GpRegMask) + 2
	body := []any{
		Valu("load", ssaop.OpLoad, i64, 0, nil, "ptr", "mem"),
	}
	for i := range npad {
		body = append(body, Valu(fmt.Sprintf("pad%d", i), ssaop.OpAdd64, i64, 0, nil, "value", "value"))
	}
	// Make the value consumed by the store a long dependency chain, so the
	// load-store edge rather than initial adjacency determines where the load
	// may sink.
	arg := "value"
	for i := range 8 {
		name := fmt.Sprintf("filler%d", i)
		body = append(body, Valu(name, ssaop.OpAdd64, i64, 0, nil, arg, arg))
		arg = name
	}
	body = append(body,
		Valu("store", ssaop.OpStore, types.TypeMem, 0, i64, "ptr", arg, "mem"),
		Valu("use", ssaop.OpNeg64, i64, 0, nil, "load"),
		Valu("useB", ssaop.OpNeg64, i64, 0, nil, "load"),
		Valu("store2", ssaop.OpStore, types.TypeMem, 0, i64, "ptr", "use", "store"))
	for i := range npad {
		body = append(body, Valu(fmt.Sprintf("paduse%d", i), ssaop.OpNeg64, i64, 0, nil, fmt.Sprintf("pad%d", i)))
	}
	body = append(body, Goto("exit"))
	fun := c.Fun("entry",
		Bloc("entry",
			Valu("mem", ssaop.OpInitMem, types.TypeMem, 0, nil),
			Valu("ptr", ssaop.OpConst64, i64, 0xABCD, nil),
			Valu("value", ssaop.OpConst64, i64, 12, nil),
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

func TestScheduleKeepRematerializeableLeaf(t *testing.T) {
	// The distant use would otherwise pull the leaf across the call. Regalloc
	// ignores its scheduled position and recreates it at the use itself.
	c := testConfig(t)
	i64 := c.config.Types.Int64
	body := []any{
		Valu("leaf", ssaop.OpAMD64MOVQconst, i64, 1, nil),
		Valu("gate", ssaop.OpAMD64MOVQconst, i64, 2, nil),
	}
	body = negChain(body, i64, "gate", 8)
	body = append(body,
		Valu("store", ssaop.OpStore, types.TypeMem, 0, i64, "ptr", "filler7", "mem"),
		Valu("call", ssaop.OpAMD64CALLstatic, types.TypeMem, 0, AuxCallLSym("f"), "store"),
		Valu("use", ssaop.OpNeg64, i64, 0, nil, "leaf"),
		Valu("store2", ssaop.OpStore, types.TypeMem, 0, i64, "ptr", "use", "call"),
		Goto("exit"))
	fun := c.Fun("entry",
		Bloc("entry",
			Valu("mem", ssaop.OpInitMem, types.TypeMem, 0, nil),
			Valu("ptr", ssaop.OpAMD64MOVQconst, i64, 1, nil),
			Goto("body")),
		Bloc("body", body...),
		Bloc("exit",
			Exit("store2")))
	schedule(fun.f)
	if leaf, call := valueIndex(fun.values["leaf"]), valueIndex(fun.values["call"]); leaf >= call {
		t.Errorf("rematerializeable leaf moved across call: leaf at %d, call at %d", leaf, call)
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
