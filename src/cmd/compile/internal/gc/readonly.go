// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gc

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/noder"
	"cmd/compile/internal/ssagen"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// markReadonlyGlobals marks package-level variables as read-only if we
// can prove they are never written to after static initialization.
//
// Placing such variables in read-only memory allows the SSA backend to
// constant-fold loads from them (see symIsRO uses in the rewrite
// rules). This is particularly valuable on architectures like riscv64
// where ALU instructions can take neither memory operands nor wide
// immediates: keeping a loop-invariant table like crypto/md5._K in
// registers causes heavy register pressure and spills, whereas folded
// constants are rematerializable and consume no registers across their
// live ranges.
//
// A variable is eligible if:
//   - it is declared in the local package, unexported, and not linknamed
//     (so no other package can name it; note that a //go:linkname
//     directive in another package referring to this symbol is already
//     outside the unsafe.Pointer compatibility guidelines),
//   - it is not referenced from assembly code in this package,
//   - its address is never taken (which also covers slicing of arrays
//     and writes through derived pointers),
//   - its type contains no pointers (pointer writes by the GC or
//     linker-initialized relocations would need writable memory),
//   - it has a fully static initializer (its init assignment was
//     consumed by staticinit; any residual dynamic initialization is a
//     write and disqualifies it below),
//   - no function in the package assigns to it.
//
// It must run after pkginit.MakeTask (so static initialization has been
// scheduled) and before functions and globals are written out.
func markReadonlyGlobals(symABIs *ssagen.SymABIs) {
	if base.Flag.ASan {
		// ASan instruments global variables with redzones and
		// expects them to be writable data.
		return
	}

	// Collect candidate globals.
	candidates := make(map[*ir.Name]bool)
	for _, n := range typecheck.Target.Externs {
		if n.Op() != ir.ONAME || n.Class != ir.PEXTERN {
			continue
		}
		if n.Sym().Pkg != types.LocalPkg {
			continue
		}
		if types.IsExported(n.Sym().Name) || n.Sym().Linkname != "" {
			continue
		}
		if n.Readonly() || n.Addrtaken() || n.CoverageAuxVar() || n.Embed != nil {
			continue
		}
		// Exclude compiler-generated symbols such as staticinit temps
		// (.stmp_N). Their addresses can be embedded in the static data
		// of other symbols (e.g. slice headers), so writes through those
		// pointers are invisible to the IR scan below.
		if n.Linksym().Static() {
			continue
		}
		if n.Type() == nil || n.Type().HasPointers() {
			continue
		}
		if symABIs.HasRef(n.Sym()) {
			continue
		}
		// Generic function bodies are compiled in importing packages,
		// so writes in them are invisible to the scan below.
		if noder.GenericReferencedGlobals[n.Sym().Name] {
			continue
		}
		candidates[n] = true
	}
	if len(candidates) == 0 {
		return
	}

	// Remove candidates that are assigned to anywhere in the package.
	// The address-taken check above covers indirect writes.
	unname := func(x ir.Node) *ir.Name {
		if x == nil {
			return nil
		}
		n, ok := ir.OuterValue(x).(*ir.Name)
		if !ok {
			return nil
		}
		return n.Canonical()
	}
	disqualify := func(x ir.Node) {
		if n := unname(x); n != nil {
			delete(candidates, n)
		}
	}
	do := func(x ir.Node) {
		switch x.Op() {
		case ir.OAS:
			x := x.(*ir.AssignStmt)
			disqualify(x.X)
		case ir.OAS2, ir.OAS2FUNC, ir.OAS2MAPR, ir.OAS2DOTTYPE, ir.OAS2RECV, ir.OSELRECV2:
			x := x.(*ir.AssignListStmt)
			for _, p := range x.Lhs {
				disqualify(p)
			}
		case ir.OASOP:
			x := x.(*ir.AssignOpStmt)
			disqualify(x.X)
		case ir.ORANGE:
			x := x.(*ir.RangeStmt)
			disqualify(x.Key)
			disqualify(x.Value)
		case ir.OLINKSYMOFFSET:
			// Conservatively treat unsafe linksym access as a write.
			x := x.(*ir.LinksymOffsetExpr)
			for n := range candidates {
				if n.Linksym() == x.Linksym {
					delete(candidates, n)
				}
			}
		}
	}
	for _, fn := range typecheck.Target.Funcs {
		if len(candidates) == 0 {
			return
		}
		ir.VisitFuncAndClosures(fn, func(x ir.Node) { do(x) })
	}

	for n := range candidates {
		n.MarkReadonly()
		if base.Flag.LowerM > 1 {
			base.WarnfAt(n.Pos(), "%v is never written; marking read-only", n)
		}
	}
}
