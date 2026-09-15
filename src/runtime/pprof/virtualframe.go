// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pprof

import (
	"encoding/binary"
	"fmt"
	"internal/abi"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"
)

// Virtual frame unwinding descriptors
//
// An interpreter loop marked with //go:virtualframe exposes its
// active guest frame to the Go runtime's profiler via a local pointer
// variable. Because unwinding may need to occur in an asynchronously
// signal (SIGPROF) handler, the runtime cannot execute arbitrary Go
// callbacks to inspect guest frames. Instead, the interpreter
// registers a pair of declarative bytecode programs---one ("code") to
// identify the function and another ("pc") to returns its current
// program counter---that the signal handler interprets safely within
// read-only bounds checks. The code must be a pointer and the pc a
// numeric (uintptr) value (though this could be generalized).
//
// The PtrOp, IfaceOp, and ScalarOp types form a static builder for a
// very limited domain-specific expression language for constructing
// these bytecode programs. Parameterizing each step by both the root
// anchor type and the current target type enforces well-typed
// dereference chains at compile time: pointer fields can be further
// dereferenced, interface fields require an explicit type assertion
// before further traversal, and scalar integer fields terminate the
// chain. [RegisterVirtualFrame] statically verifies that both
// programs originate from the same root type and that the symbolizer
// callback matches the final code pointer type.
//
// [Q. what can we assume about racily updated interfaces? Must we
// eliminate support for interfaces?]
//
// Because these chains of operations may need to access unexported
// fields of the interpreter's representation, we cannot use
// reflection to achieve field access. If we trusted the user to
// provide the field offset (from unsafe.Offset), the client code
// could use this mechanism to cause the unwinder to access fields
// they can't themselves access. [Q. How bad would that be really?]
// And although Go methods have a first class denotation (e.g.
// (*T).Foo) there is no analogous notation for identifying Go struct
// fields. So, wefield selectors are expressed as functions of the
// form
//
//	func (ptr *MyStructType) *MyFieldType { return &ptr.field }
//
// The implementation calls this function on a new(MyStructType),
// checks that the resulting address is within the struct, then
// recovers the field offset. This ensures that the unwinder will only
// access fields that the user code can also access. The actual
// function is never called again.

// Integer constrains the scalar integer types supported as virtual PC values.
type Integer interface {
	~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~uintptr |
		~int | ~int8 | ~int16 | ~int32 | ~int64
}

// PtrOp represents an unwinder evaluation path starting from an anchor variable
// of type Root and evaluating to a struct pointer of type *T.
type PtrOp[Root, T any] struct {
	code []byte
}

// IfaceOp represents an unwinder evaluation path evaluating to an interface of type I.
type IfaceOp[Root, I any] struct {
	code []byte
}

// ScalarOp represents a terminal unwinder evaluation path evaluating to a scalar integer of type S.
type ScalarOp[Root any, S Integer] struct {
	code []byte
}

// Var starts an evaluation path from the //go:virtualframe local variable of pointer type P (*T).
func Var[P ~*T, T any]() PtrOp[P, T] {
	return PtrOp[P, T]{}
}

func fieldOffset[T, FieldPtr any](sel func(*T) FieldPtr, fieldSize uintptr) uint16 {
	tStruct := reflect.TypeFor[T]()
	if tStruct.Kind() != reflect.Struct {
		panic(fmt.Sprintf("pprof: receiver type %v must be a struct", tStruct))
	}
	dummyVal := reflect.New(tStruct)
	dummy := dummyVal.Interface().(*T)
	base := uintptr(dummyVal.UnsafePointer())
	fieldAddr := uintptr(reflect.ValueOf(sel(dummy)).UnsafePointer())
	if fieldAddr < base || fieldAddr-base+fieldSize > tStruct.Size() {
		panic("pprof: selector returned pointer outside struct bounds")
	}
	off := fieldAddr - base
	if off > 0xffff {
		panic("pprof: struct field offset exceeds 64KiB")
	}
	return uint16(off)
}

// PtrField advances the evaluation path by dereferencing a pointer field (*F) within *T.
func (op PtrOp[Root, T]) PtrField[F any](selector func(*T) **F) PtrOp[Root, F] {
	offset := fieldOffset(selector, unsafe.Sizeof((*F)(nil)))
	code := make([]byte, len(op.code), len(op.code)+4)
	copy(code, op.code)
	code = append(code, 1) // opCheckNonNil
	code = append(code, 2) // opDerefPtr
	var offBytes [2]byte
	binary.LittleEndian.PutUint16(offBytes[:], offset)
	code = append(code, offBytes[:]...)
	return PtrOp[Root, F]{code: code}
}

// IfaceField advances the evaluation path to an interface field (I) within *T.
func (op PtrOp[Root, T]) IfaceField[I any](selector func(*T) *I) IfaceOp[Root, I] {
	tIface := reflect.TypeFor[I]()
	if tIface.Kind() != reflect.Interface {
		panic(fmt.Sprintf("pprof.PtrOp.IfaceField: field type %v must be an interface", tIface))
	}
	offset := fieldOffset(selector, tIface.Size())
	code := make([]byte, len(op.code), len(op.code)+4)
	copy(code, op.code)
	code = append(code, 1) // opCheckNonNil
	code = append(code, 4) // opAddOffset
	var offBytes [2]byte
	binary.LittleEndian.PutUint16(offBytes[:], offset)
	code = append(code, offBytes[:]...)
	return IfaceOp[Root, I]{code: code}
}

// ScalarField terminates the evaluation path by loading a scalar integer field (S) within *T.
func (op PtrOp[Root, T]) ScalarField[S Integer](selector func(*T) *S) ScalarOp[Root, S] {
	tField := reflect.TypeFor[S]()
	offset := fieldOffset(selector, tField.Size())
	code := make([]byte, len(op.code), len(op.code)+5)
	copy(code, op.code)
	code = append(code, 1) // opCheckNonNil
	code = append(code, 3) // opLoadUintptr
	var offBytes [2]byte
	binary.LittleEndian.PutUint16(offBytes[:], offset)
	code = append(code, offBytes[:]...)
	code = append(code, uint8(tField.Size()))
	return ScalarOp[Root, S]{code: code}
}

// TypeAssert advances the evaluation path by asserting that an interface value I
// holds dynamic concrete pointer type P (*Target).
// On g0, the unwinder verifies that iface.tab matches P, safely aborting
// if the interface contains an unexpected concrete type.
func (op IfaceOp[Root, I]) TypeAssert[P ~*Target, Target any]() PtrOp[Root, Target] {
	tIface := reflect.TypeFor[I]()
	tTarget := reflect.TypeFor[P]()
	if !tTarget.Implements(tIface) {
		panic(fmt.Sprintf("pprof.IfaceOp.TypeAssert: %v does not implement %v", tTarget, tIface))
	}

	var iface I
	var zero P
	iface = any(zero).(I)
	expectedItab := *(*uintptr)(unsafe.Pointer(&iface))

	code := make([]byte, len(op.code), len(op.code)+2+int(unsafe.Sizeof(uintptr(0))))
	copy(code, op.code)
	code = append(code, 5) // opAssertItab
	var itabBytes [unsafe.Sizeof(uintptr(0))]byte
	for b := 0; b < len(itabBytes); b++ {
		itabBytes[b] = byte(expectedItab >> (8 * b))
	}
	code = append(code, itabBytes[:]...)
	code = append(code, 1) // opCheckNonNil

	return PtrOp[Root, Target]{code: code}
}

type frameDecoder func(code unsafe.Pointer, pc uintptr) (name, file string, line int)

// The runtime stores retained code pointers as words in the profiling buffer.
// They are not addresses computed by Go pointer arithmetic.
//
//go:nocheckptr
func virtualCodePointer(word uintptr) unsafe.Pointer { return unsafe.Pointer(word) }

var (
	decoders   atomic.Pointer[map[uintptr]frameDecoder]
	decodersMu sync.Mutex
)

func init() {
	empty := make(map[uintptr]frameDecoder)
	decoders.Store(&empty)
	runtime_setVirtualFrameSymbolizer(decodeVirtualFrame)
}

func runtime_setVirtualFrameSymbolizer(func(uintptr, unsafe.Pointer, uintptr) (string, string, int))

func abiTypeFor[T any]() *abi.Type {
	var zero *T
	eface := any(zero)
	ptrType := *(**abi.PtrType)(unsafe.Pointer(&eface))
	return ptrType.Elem
}

func runtime_registerVirtualFrame(entryPC uintptr, expectedType *abi.Type, codeOp, pcOp []byte) uintptr

// RegisterVirtualFrame registers a virtual stack frame extractor and user-space
// symbol decoder for the given interpreter loop function entryFn.
//
// entryFn must be a function or method expression annotated with //go:virtualframe <var>,
// where <var> has static type Root.
func RegisterVirtualFrame[
	Root any,
	Code any,
	PC Integer,
](
	entryFn any,
	codeOp PtrOp[Root, Code],
	pcOp ScalarOp[Root, PC],
	symbolize func(code *Code, pc PC) (name, file string, line int),
) {
	if symbolize == nil {
		panic("pprof.RegisterVirtualFrame: nil symbolize function")
	}
	v := reflect.ValueOf(entryFn)
	if v.Kind() != reflect.Func {
		panic("pprof.RegisterVirtualFrame: entryFn must be a function")
	}
	entryPC := runtime.FuncForPC(v.Pointer()).Entry()
	rootType := abiTypeFor[Root]()

	canonicalEntry := runtime_registerVirtualFrame(entryPC, rootType, codeOp.code, pcOp.code)

	wrapped := func(code unsafe.Pointer, pc uintptr) (string, string, int) {
		return symbolize((*Code)(code), PC(pc))
	}

	decodersMu.Lock()
	defer decodersMu.Unlock()

	cur := *decoders.Load()
	newMap := make(map[uintptr]frameDecoder, len(cur)+1)
	for k, val := range cur {
		newMap[k] = val
	}
	newMap[canonicalEntry] = wrapped
	decoders.Store(&newMap)
}
