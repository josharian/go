// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package trace_test

import (
	"bytes"
	inttrace "internal/trace"
	"internal/trace/testtrace"
	"io"
	"runtime"
	"runtime/pprof"
	"runtime/trace"
	"slices"
	"testing"
	"time"
)

func TestSubscribers(t *testing.T) {
	validate := func(t *testing.T, source string, tr []byte) {
		t.Log("validating", source)
		defer func() {
			if t.Failed() {
				testtrace.Dump(t, "TestSubscribers."+source, tr, *dumpTraces)
			}
		}()

		// Prepare to read the trace snapshot.
		r, err := inttrace.NewReader(bytes.NewReader(tr))
		if err != nil {
			t.Errorf("unexpected error creating trace reader for %s: %v", source, err)
			return
		}

		v := testtrace.NewValidator()
		// These platforms can't guarantee a monotonically increasing clock reading in a short trace.
		if runtime.GOOS == "windows" || runtime.GOARCH == "wasm" {
			v.SkipClockSnapshotChecks()
		}
		// Make sure there are Sync events: at the start and end.
		var syncs []int
		evs := 0
		for {
			ev, err := r.ReadEvent()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Errorf("unexpected error reading trace for %s: %v", source, err)
				break
			}
			if err := v.Event(ev); err != nil {
				t.Errorf("event validation failed: %s", err)
				break
			}
			if ev.Kind() == inttrace.EventSync {
				syncs = append(syncs, evs)
			}
			evs++
		}
		if !t.Failed() {
			ends := []int{syncs[0], syncs[len(syncs)-1]}
			if wantEnds := []int{0, evs - 1}; !slices.Equal(wantEnds, ends) {
				t.Errorf("expected a sync event at each end of the trace, found sync events at %d instead of %d for %s",
					ends, wantEnds, source)
			}
		}
	}

	validateTraces := func(t *testing.T, trace, frTrace *bytes.Buffer) {
		validate(t, "tracer", trace.Bytes())
		validate(t, "flightRecorder", frTrace.Bytes())
	}
	startFlightRecorder := func(t *testing.T) *trace.FlightRecorder {
		fr := trace.NewFlightRecorder(trace.FlightRecorderConfig{})
		if err := fr.Start(); err != nil {
			t.Fatalf("unexpected error creating flight recorder: %v", err)
		}
		return fr
	}
	startTrace := func(t *testing.T, w io.Writer) {
		if err := trace.Start(w); err != nil {
			t.Fatalf("unexpected error starting flight recorder: %v", err)
		}
	}
	stopFlightRecorder := func(t *testing.T, fr *trace.FlightRecorder, w io.Writer) {
		if _, err := fr.WriteTo(w); err != nil {
			t.Fatalf("unexpected error writing trace from flight recorder: %v", err)
		}
		fr.Stop()
	}
	stopTrace := func() {
		trace.Stop()
	}
	t.Run("start(flight)_start(trace)_stop(trace)_stop(flight)", func(t *testing.T) {
		if trace.IsEnabled() {
			t.Skip("skipping because trace is already enabled")
		}
		frBuf := new(bytes.Buffer)
		tBuf := new(bytes.Buffer)
		fr := startFlightRecorder(t)
		defer fr.Stop()
		startTrace(t, tBuf)
		defer trace.Stop()
		stopTrace()
		stopFlightRecorder(t, fr, frBuf)
		validateTraces(t, tBuf, frBuf)
	})
	t.Run("start(trace)_start(flight)_stop(trace)_stop(flight)", func(t *testing.T) {
		if trace.IsEnabled() {
			t.Skip("skipping because trace is already enabled")
		}
		frBuf := new(bytes.Buffer)
		tBuf := new(bytes.Buffer)
		startTrace(t, tBuf)
		defer trace.Stop()
		fr := startFlightRecorder(t)
		defer fr.Stop()
		stopTrace()
		stopFlightRecorder(t, fr, frBuf)
		validateTraces(t, tBuf, frBuf)
	})
	t.Run("start(flight)_stop(flight)_start(trace)_stop(trace)", func(t *testing.T) {
		if trace.IsEnabled() {
			t.Skip("skipping because trace is already enabled")
		}
		frBuf := new(bytes.Buffer)
		tBuf := new(bytes.Buffer)
		fr := startFlightRecorder(t)
		defer fr.Stop()
		stopFlightRecorder(t, fr, frBuf)
		startTrace(t, tBuf)
		defer trace.Stop()
		stopTrace()
		validateTraces(t, tBuf, frBuf)
	})
	t.Run("start(flight)_stop(flight)_start(trace)_stop(trace)", func(t *testing.T) {
		if trace.IsEnabled() {
			t.Skip("skipping because trace is already enabled")
		}
		frBuf := new(bytes.Buffer)
		tBuf := new(bytes.Buffer)
		fr := startFlightRecorder(t)
		defer fr.Stop()
		stopFlightRecorder(t, fr, frBuf)
		startTrace(t, tBuf)
		defer trace.Stop()
		stopTrace()
		validateTraces(t, tBuf, frBuf)
	})
	t.Run("start(flight)_start(trace)_stop(flight)_stop(trace)", func(t *testing.T) {
		if trace.IsEnabled() {
			t.Skip("skipping because trace is already enabled")
		}
		frBuf := new(bytes.Buffer)
		tBuf := new(bytes.Buffer)
		fr := startFlightRecorder(t)
		defer fr.Stop()
		startTrace(t, tBuf)
		defer trace.Stop()
		stopFlightRecorder(t, fr, frBuf)
		stopTrace()
		validateTraces(t, tBuf, frBuf)
	})
}

type virtualCPUCode struct{ file string }
type virtualCPUFrame struct {
	code *virtualCPUCode
	pc   uint64
}

func init() {
	root := pprof.Var[*virtualCPUFrame]()
	for _, fn := range []any{virtualCPUWork, virtualCPUArgWork} {
		pprof.RegisterVirtualFrame(fn,
			root.PtrField(func(fr *virtualCPUFrame) **virtualCPUCode { return &fr.code }),
			root.ScalarField(func(fr *virtualCPUFrame) *uint64 { return &fr.pc }),
			func(code *virtualCPUCode, pc uint64) (string, string, int) {
				// A decoder may allocate or block, as a DWARF resolver does.
				runtime.Gosched()
				return "guest.leaf", code.file, int(pc)
			})
	}
}

var virtualCPUSink uint64

//go:noinline
//go:virtualframe fr
func virtualCPUWork(code *virtualCPUCode, pc uint64) {
	fr := &virtualCPUFrame{code: code, pc: pc}
	virtualCPUArgWork(fr)
	runtime.KeepAlive(fr)
}

//go:noinline
//go:virtualframe fr
func virtualCPUArgWork(fr *virtualCPUFrame) {
	start := time.Now()
	var x uint64
	for time.Since(start) < 500*time.Millisecond {
		for i := uint64(0); i < 100000; i++ {
			x = (x^i)*1664525 + 1013904223
		}
	}
	virtualCPUSink = x
	runtime.KeepAlive(fr)
}

func TestVirtualFrameCPU(t *testing.T) {
	if runtime.GOARCH == "wasm" {
		t.Skip("CPU profiling is not supported on wasm")
	}
	codeA, codeB := &virtualCPUCode{file: "/guest/a.rs"}, &virtualCPUCode{file: "/guest/b.rs"}
	var tr, cpu bytes.Buffer
	if err := trace.Start(&tr); err != nil {
		t.Fatal(err)
	}
	if err := pprof.StartCPUProfile(&cpu); err != nil {
		trace.Stop()
		t.Fatal(err)
	}
	virtualCPUWork(codeA, 11)
	runtime.GC()
	virtualCPUWork(codeB, 222)
	pprof.StopCPUProfile()
	// The trace must retain descriptors even after the CPU profiler releases them.
	runtime.GC()
	trace.Stop()

	r, err := inttrace.NewReader(bytes.NewReader(tr.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	nested := false
	for {
		ev, err := r.ReadEvent()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		guests := 0
		for f := range ev.Stack().Frames() {
			if f.Func == "runtime._VirtualFrameMarker" {
				t.Fatal("undecoded virtual frame marker in trace")
			}
			if f.Func != "guest.leaf" {
				continue
			}
			if ev.Kind() != inttrace.EventStackSample {
				t.Fatalf("guest frame in unexpected event %v", ev.Kind())
			}
			want := uint64(11)
			if f.File == "/guest/b.rs" {
				want = 222
			} else if f.File != "/guest/a.rs" {
				t.Fatalf("guest filename = %q", f.File)
			}
			if f.Line != want {
				t.Fatalf("guest line = %d, want %d for %s", f.Line, want, f.File)
			}
			seen[f.File] = true
			guests++
		}
		nested = nested || guests == 2
	}
	if len(seen) != 2 {
		t.Fatalf("sampled guest files = %v, want a.rs and b.rs", seen)
	}
	if !nested {
		t.Fatal("no sample contains both local and parameter virtual frames")
	}
}
