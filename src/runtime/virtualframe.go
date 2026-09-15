// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package runtime

import (
	"internal/abi"
	"internal/goarch"
	"internal/runtime/sys"
	"unsafe"
)

const (
	opCheckNonNil = 1
	opDerefPtr    = 2
	opLoadUintptr = 3
	opAddOffset   = 4
	opAssertItab  = 5
)

// _VirtualFrameMarker is a sentinel function PC used to mark synthesized virtual frames
// in the profile buffer.
func _VirtualFrameMarker() { _VirtualFrameMarker() }

var virtualFrameMarkerPC = abi.FuncPCABIInternal(_VirtualFrameMarker) + sys.PCQuantum

var virtualFrameSymbolizer func(uintptr, unsafe.Pointer, uintptr) (string, string, int)

//go:linkname pprof_setVirtualFrameSymbolizer runtime/pprof.runtime_setVirtualFrameSymbolizer
func pprof_setVirtualFrameSymbolizer(symbolize func(uintptr, unsafe.Pointer, uintptr) (string, string, int)) {
	virtualFrameSymbolizer = symbolize
}

//go:linkname runtime_virtualFrameMarkerPC runtime/pprof.runtime_virtualFrameMarkerPC
func runtime_virtualFrameMarkerPC() uintptr {
	return virtualFrameMarkerPC
}

type virtualFrameSpec struct {
	entryPC uintptr
	codeOp  []byte
	pcOp    []byte
}

var (
	virtualFrameSpecs    [16]virtualFrameSpec
	numVirtualFrameSpecs int
)

//go:linkname runtime_registerVirtualFrame runtime/pprof.runtime_registerVirtualFrame
func runtime_registerVirtualFrame(entryPC uintptr, expectedType *_type, codeOp, pcOp []byte) uintptr {
	f := findfunc(entryPC)
	if !f.valid() {
		panic("pprof.RegisterVirtualFrame: invalid function entry PC")
	}
	fd := funcdata(f, abi.FUNCDATA_VirtualFrame)
	if fd == nil {
		panic("pprof.RegisterVirtualFrame: function " + funcname(f) + " missing //go:virtualframe directive")
	}
	typeOff := *(*typeOff)(add(fd, 8))
	recordedType := resolveTypeOff(unsafe.Pointer(f.datap.types), typeOff)
	if recordedType != expectedType {
		panic("pprof.RegisterVirtualFrame: virtualframe variable type mismatch in " + funcname(f) +
			": function has " + toRType(recordedType).string() +
			", Var has " + toRType(expectedType).string())
	}
	if numVirtualFrameSpecs >= len(virtualFrameSpecs) {
		throw("too many virtual frame specs registered")
	}
	entry := f.entry()
	virtualFrameSpecs[numVirtualFrameSpecs] = virtualFrameSpec{
		entryPC: entry,
		codeOp:  codeOp,
		pcOp:    pcOp,
	}
	numVirtualFrameSpecs++
	return entry
}

// isReadableObjectRange checks whether [base+off, base+off+size) is readable
// within the same allocated object or memory region as base.
//
//go:nosplit
func isReadableObjectRange(base unsafe.Pointer, off uintptr, size uintptr, gp *g) bool {
	p := uintptr(base)
	if p < 4096 {
		return false
	}
	target := p + off
	if target < p || target+size < target {
		return false
	}
	if gp != nil && gp.stack.lo <= p && p < gp.stack.hi {
		return target+size <= gp.stack.hi
	}
	if s := spanOfHeap(p); s != nil {
		objIndex := s.objIndex(p)
		if s.isFree(objIndex) {
			return false
		}
		objBase := s.base() + objIndex*s.elemsize
		return target+size <= objBase+s.elemsize
	}
	for md := &firstmoduledata; md != nil; md = md.next {
		if md.data <= p && p < md.edata {
			return target+size <= md.edata
		}
		if md.bss <= p && p < md.ebss {
			return target+size <= md.ebss
		}
		if md.noptrdata <= p && p < md.enoptrdata {
			return target+size <= md.enoptrdata
		}
		if md.noptrbss <= p && p < md.enoptrbss {
			return target+size <= md.enoptrbss
		}
		if md.rodata <= p && p < md.etypes {
			return target+size <= md.etypes
		}
	}
	return false
}

//go:nosplit
func evalVirtualPtr(code []byte, base unsafe.Pointer, gp *g) (unsafe.Pointer, bool) {
	curr := base
	i := 0
	for i < len(code) {
		op := code[i]
		i++
		switch op {
		case opCheckNonNil:
			if !isReadableObjectRange(curr, 0, 1, gp) {
				return nil, false
			}
		case opDerefPtr:
			if i+2 > len(code) {
				return nil, false
			}
			off := uintptr(code[i]) | (uintptr(code[i+1]) << 8)
			i += 2
			if !isReadableObjectRange(curr, off, goarch.PtrSize, gp) {
				return nil, false
			}
			curr = *(*unsafe.Pointer)(add(curr, off))
			if !isReadableObjectRange(curr, 0, 1, gp) {
				return nil, false
			}
		case opAddOffset:
			if i+2 > len(code) {
				return nil, false
			}
			off := uintptr(code[i]) | (uintptr(code[i+1]) << 8)
			i += 2
			if !isReadableObjectRange(curr, off, 1, gp) {
				return nil, false
			}
			curr = add(curr, off)
		case opAssertItab:
			if i+goarch.PtrSize > len(code) {
				return nil, false
			}
			var expectedItab uintptr
			for b := 0; b < goarch.PtrSize; b++ {
				expectedItab |= uintptr(code[i+b]) << (8 * b)
			}
			i += goarch.PtrSize
			if !isReadableObjectRange(curr, 0, 2*goarch.PtrSize, gp) {
				return nil, false
			}
			tab := *(*uintptr)(curr)
			if tab != expectedItab {
				return nil, false
			}
			curr = *(*unsafe.Pointer)(add(curr, goarch.PtrSize))
			if !isReadableObjectRange(curr, 0, 1, gp) {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	return curr, true
}

//go:nosplit
func evalVirtualUintptr(code []byte, base unsafe.Pointer, gp *g) (uintptr, bool) {
	if len(code) < 4 {
		return 0, false
	}
	prefix := code[:len(code)-4]
	tail := code[len(code)-4:]
	if tail[0] != opLoadUintptr {
		return 0, false
	}
	off := uintptr(tail[1]) | (uintptr(tail[2]) << 8)
	sz := uintptr(tail[3])
	ptr, ok := evalVirtualPtr(prefix, base, gp)
	if !ok || !isReadableObjectRange(ptr, off, sz, gp) {
		return 0, false
	}
	addr := add(ptr, off)
	switch sz {
	case 1:
		return uintptr(*(*uint8)(addr)), true
	case 2:
		return uintptr(*(*uint16)(addr)), true
	case 4:
		return uintptr(*(*uint32)(addr)), true
	case 8:
		return uintptr(*(*uint64)(addr)), true
	default:
		return 0, false
	}
}

//go:nosplit
func evalVirtualFrame(frame *stkframe, gp *g) (pc uintptr, codePtr unsafe.Pointer, ok bool) {
	f := frame.fn
	fd := funcdata(f, abi.FUNCDATA_VirtualFrame)
	if fd == nil {
		return 0, nil, false
	}
	entry := f.entry()
	minPCOff := *(*uint32)(add(fd, 4))
	if frame.pc < entry || frame.pc-entry < uintptr(minPCOff) {
		return 0, nil, false
	}
	slotOff := *(*int32)(fd)
	var base uintptr
	if slotOff < 0 {
		base = frame.varp
	} else {
		base = frame.argp
	}
	slotAddr := base + uintptr(slotOff)
	if slotOff < 0 {
		if slotAddr < frame.sp || slotAddr+goarch.PtrSize > frame.varp {
			return 0, nil, false
		}
	} else {
		if slotAddr < frame.argp || (gp != nil && slotAddr+goarch.PtrSize > gp.stack.hi) {
			return 0, nil, false
		}
	}
	if gp != nil && (slotAddr < gp.stack.lo || slotAddr+goarch.PtrSize > gp.stack.hi) {
		return 0, nil, false
	}
	anchor := *(*unsafe.Pointer)(unsafe.Pointer(slotAddr))
	if !isReadableObjectRange(anchor, 0, 1, gp) {
		return 0, nil, false
	}

	var spec *virtualFrameSpec
	for i := 0; i < numVirtualFrameSpecs; i++ {
		if virtualFrameSpecs[i].entryPC == entry {
			spec = &virtualFrameSpecs[i]
			break
		}
	}
	if spec == nil {
		return 0, nil, false
	}

	codeVal, ok := evalVirtualPtr(spec.codeOp, anchor, gp)
	if !ok || codeVal == nil {
		return 0, nil, false
	}
	pcVal, ok := evalVirtualUintptr(spec.pcOp, anchor, gp)
	if !ok {
		return 0, nil, false
	}
	return pcVal, codeVal, true
}
