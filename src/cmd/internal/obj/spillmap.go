// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package obj

// Spill-site instrumentation.
//
// When the environment variable GOSPILLDIR is set, the compiler
// records the final machine-code location of every register spill
// store and reload (post-register-allocation OpStoreReg/OpLoadReg
// values, marked by cmd/compile/internal/ssagen) and writes a
// per-package map file $GOSPILLDIR/<pkg>.spill.
//
// The file begins with a "# pkg <pkgpath>" line. Each subsequent
// line describes one spill site, tab-separated:
//
//	funcsym  abi  pcoff  kind  reason  width  opcode  slotoff  file:line
//
// pcoff is the function-relative byte offset of the instruction.
// The absolute PC in a linked binary is the function symbol's
// address (e.g. from go tool nm) plus pcoff; the linker does not
// alter instruction layout within a function on amd64.
// slotoff is the SP-relative offset of the spill slot.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Spill mark kinds, stored in bits 0-1 of Prog.SpillMark.
const (
	SpillNone  = 0
	SpillStore = 1 // register -> stack slot (OpStoreReg)
	SpillLoad  = 2 // stack slot -> register (OpLoadReg)
)

// Spill reasons, stored in bits 5-7 of Prog.SpillMark.
// Set by the register allocator; see regalloc.go.
const (
	SpillReasonUnknown  = 0
	SpillReasonCall     = 1 // reload; a call intervened since the value was last in a register
	SpillReasonPressure = 2 // reload; the value was evicted by register pressure
	SpillReasonShuffle  = 3 // load or store inserted by merge-edge shuffling
	SpillReasonArg      = 4 // reload of a stack-passed argument
	SpillReasonDef      = 5 // spill store at value definition
)

var spillReasonNames = [8]string{
	"unknown", "call", "pressure", "shuffle", "arg", "def", "?6", "?7",
}

// SetSpillMark marks p as a spill store or reload of the given
// width in bytes, created by the register allocator for the given
// reason (a SpillReason constant).
func (p *Prog) SetSpillMark(kind uint8, width int64, reason uint8) {
	log2 := uint8(0)
	for w := int64(1); w < width; w <<= 1 {
		log2++
	}
	p.SpillMark = kind | log2<<2 | reason<<5
}

func (p *Prog) spillKind() uint8    { return p.SpillMark & 3 }
func (p *Prog) spillWidth() int64   { return 1 << (p.SpillMark >> 2 & 7) }
func (p *Prog) spillReason() string { return spillReasonNames[p.SpillMark>>5] }

var spillDir = sync.OnceValue(func() string { return os.Getenv("GOSPILLDIR") })

// logSpills appends spill-map lines for the assembled function s to
// the package's spill log. It must be called after assembly, when
// Prog.Pc values are final machine-code offsets.
func (ctxt *Link) logSpills(s *LSym) {
	if spillDir() == "" {
		return
	}
	var buf []byte
	for p := s.Func().Text; p != nil; p = p.Link {
		if p.SpillMark == SpillNone {
			continue
		}
		kind := "store"
		slotoff := p.To.Offset
		if p.spillKind() == SpillLoad {
			kind = "load"
			slotoff = p.From.Offset
		}
		pos := ctxt.PosTable.Pos(p.Pos)
		buf = fmt.Appendf(buf, "%s\t%d\t%d\t%s\t%s\t%d\t%s\t%d\t%s:%d\n",
			s.Name, s.ABI(), p.Pc, kind, p.spillReason(), p.spillWidth(), p.As, slotoff, pos.Filename(), pos.Line())
	}
	if buf == nil {
		return
	}
	ctxt.spillMapMu.Lock()
	ctxt.spillMapBuf = append(ctxt.spillMapBuf, buf...)
	ctxt.spillMapMu.Unlock()
}

// flushSpillMap writes the accumulated spill map for this package,
// if any. Called once, from WriteObjFile.
func (ctxt *Link) flushSpillMap() {
	if spillDir() == "" || len(ctxt.spillMapBuf) == 0 {
		return
	}
	name := strings.ReplaceAll(ctxt.Pkgpath, "/", "_") + ".spill"
	hdr := fmt.Sprintf("# pkg %s\n", ctxt.Pkgpath)
	if err := os.WriteFile(filepath.Join(spillDir(), name), append([]byte(hdr), ctxt.spillMapBuf...), 0666); err != nil {
		ctxt.Diag("writing spill map: %v", err)
	}
}
