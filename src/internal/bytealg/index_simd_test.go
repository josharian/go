// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package bytealg_test

import (
	"internal/bytealg"
	"math/rand"
	"strings"
	"testing"
)

// indexRef is a deliberately simple reference implementation.
func indexRef(s, sep string) int {
	for i := 0; i+len(sep) <= len(s); i++ {
		if s[i:i+len(sep)] == sep {
			return i
		}
	}
	return -1
}

// checkIndexSIMD calls bytealg.IndexSIMD on s and sep, checks its result
// against indexRef, and reports whether it ran to completion.
func checkIndexSIMD(t *testing.T, s, sep string) {
	t.Helper()
	if len(sep) < bytealg.IndexSIMDMinSep || len(s)-len(sep) < bytealg.IndexSIMDMinLen {
		return
	}
	want := indexRef(s, sep)
	got, resume := bytealg.IndexSIMD(s, sep)
	switch {
	case got == -2:
		// Abandoned. sep must not occur before resume, and resume must
		// leave a searchable remainder.
		if resume < 0 || resume > len(s)-len(sep) {
			t.Fatalf("IndexSIMD(%q, %q) = -2, resume %d, out of range [0, %d]",
				s, sep, resume, len(s)-len(sep))
		}
		if want >= 0 && want < resume {
			t.Fatalf("IndexSIMD(%q, %q) = -2, resume %d, but sep occurs at %d",
				s, sep, resume, want)
		}
	case got != want:
		t.Fatalf("IndexSIMD(%q, %q) = %d, want %d", s, sep, got, want)
	}

	// The same input as a []byte must behave identically.
	if gotb, resumeb := bytealg.IndexSIMD([]byte(s), []byte(sep)); gotb != got || (got == -2 && resumeb != resume) {
		t.Fatalf("IndexSIMD([]byte) = (%d, %d), string = (%d, %d)", gotb, resumeb, got, resume)
	}
}

func TestIndexSIMDRandom(t *testing.T) {
	if bytealg.IndexSIMDMinLen == 0 {
		t.Skip("no SIMD substring search on this platform")
	}
	r := rand.New(rand.NewSource(1))
	// Small alphabets make anchor bytes unselective, exercising both the
	// verification and the abandonment paths.
	for _, alpha := range []int{1, 2, 3, 8, 26} {
		mk := func(n int) string {
			b := make([]byte, n)
			for i := range b {
				b[i] = byte('a' + r.Intn(alpha))
			}
			return string(b)
		}
		for range 20000 {
			s := mk(r.Intn(300))
			// Half the time search for a substring of s, so that matches
			// are common; otherwise for an independent string.
			var sep string
			if n := r.Intn(40); n <= len(s) && r.Intn(2) == 0 {
				off := r.Intn(len(s) - n + 1)
				sep = s[off : off+n]
			} else {
				sep = mk(n)
			}
			checkIndexSIMD(t, s, sep)
		}
	}
}

func TestIndexSIMDBoundaries(t *testing.T) {
	if bytealg.IndexSIMDMinLen == 0 {
		t.Skip("no SIMD substring search on this platform")
	}
	// Place sep at every offset of s, especially the ones near the end of
	// a vector and near len(s)-len(sep), where the final overlapping
	// vector produces candidates past the last legal offset.
	for _, extra := range []int{0, 1, 2, 15, 31, 32, 33, 64, 100} {
		for _, n := range []int{2, 3, 8, 31, 32, 33, 64} {
			slen := bytealg.IndexSIMDMinLen + n + extra
			for off := 0; off+n <= slen; off++ {
				b := []byte(strings.Repeat("a", slen))
				// A run of 'b's, so that only offset off matches.
				for i := range n {
					b[off+i] = 'b'
				}
				s := string(b)
				checkIndexSIMD(t, s, strings.Repeat("b", n))
				// And a needle that cannot occur.
				checkIndexSIMD(t, s, strings.Repeat("b", n-1)+"c")
			}
		}
	}
}

func TestIndexSIMDLong(t *testing.T) {
	if bytealg.IndexSIMDMinLen == 0 {
		t.Skip("no SIMD substring search on this platform")
	}
	// A needle whose anchors match everywhere forces abandonment; check
	// that the handoff offset is still sound and that a real match after
	// the handoff point is not lost by the caller's fallback.
	s := strings.Repeat("a", 1<<16) + "b" + strings.Repeat("a", 1<<16)
	for _, n := range []int{2, 8, 64, 1000} {
		sep := strings.Repeat("a", n-1) + "b"
		want := indexRef(s, sep)
		if got := strings.Index(s, sep); got != want {
			t.Errorf("strings.Index(_, %d a's + b) = %d, want %d", n-1, got, want)
		}
		checkIndexSIMD(t, s, sep)
	}
}
