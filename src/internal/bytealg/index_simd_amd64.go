// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.simd && amd64

package bytealg

import (
	"math/bits"
	"simd/archsimd"
	"unsafe"
)

const indexSIMDEnabled = true

// vlen is the number of candidate offsets examined per SIMD step.
const vlen = 32

// indexSIMDMinLen is the smallest len(s)-len(sep) that indexSIMD accepts:
// a whole vector of candidate offsets must fit in [0, len(s)-len(sep)].
const indexSIMDMinLen = vlen - 1

// indexSIMDMinSep is the smallest len(sep) that indexSIMD accepts. With a
// single byte there is nothing to filter on beyond IndexByte, which is
// already vectorized.
const indexSIMDMinSep = 2

// maxAnchors is the largest number of anchor bytes used.
const maxAnchors = 4

// slack is how much wasted verification a scan tolerates before it decides
// its anchor bytes are not selective enough for this input. It is measured
// in the same units as cost below: multiples of the work of scanning one
// vector. It lets a scan ride out a short unlucky stretch, while bounding
// what a badly-matched needle can waste before handing off.
const slack = 8

// verifyCost is what a failed verification costs relative to scanning one
// vector, before accounting for the length of sep. Even a verification that
// fails on its first byte costs an extracted candidate offset, a bounds
// check and a call, so it is worth several vectors.
const verifyCost = 4

func indexSIMD[T string | []byte](s, sep T) (int, int) {
	n := len(sep)

	// Stage 1: anchor on the first and last bytes of sep. This costs only
	// two loads per vector, and for most needles it is selective enough
	// that verification is rare.
	off := [maxAnchors]int{0, n - 1}
	index, resume := scanAnchors(s, sep, &off, 2, 0)
	if index != -2 || n < maxAnchors {
		return index, resume
	}

	// Stage 2: anchor on four bytes spread across sep. Twice the loads per
	// vector, but far more selective on repetitive text, where a needle's
	// first and last bytes are often not enough to discriminate. For
	// n == maxAnchors the filter becomes exact.
	off = [maxAnchors]int{0, n / 3, 2 * n / 3, n - 1}
	return scanAnchors(s, sep, &off, maxAnchors, resume)
}

// scanAnchors implements indexSIMD for the k anchor offsets in off,
// beginning the search at offset start in s. It returns the results
// documented for IndexSIMD.
func scanAnchors[T string | []byte](s, sep T, off *[maxAnchors]int, k, start int) (int, int) {
	n := len(sep)
	last := len(s) - n       // last offset at which sep could start
	end := last - (vlen - 1) // last offset at which a whole vector fits

	// base[j] addresses the anchor-j byte of the candidate at offset 0, so
	// the vector at base[j]+i holds the anchor-j bytes of the candidates at
	// offsets i, i+1, ..., i+vlen-1. Every such load is in bounds because
	// off[j]+i+vlen <= (n-1)+end+vlen = len(s).
	p := unsafe.Pointer(unsafe.StringData(*(*string)(unsafe.Pointer(&s))))
	var base [maxAnchors]unsafe.Pointer
	var anchor [maxAnchors]archsimd.Uint8x32
	for j := 0; j < k; j++ {
		base[j] = unsafe.Add(p, off[j])
		anchor[j] = archsimd.BroadcastUint8x32(sep[off[j]])
	}

	// A failed verification compares up to n bytes, so it costs roughly as
	// much as scanning n/vlen vectors; scanning one vector earns back one.
	// While credit stays non-negative, the filter is paying for itself.
	cost := verifyCost + n/vlen
	credit := slack

	i := start
	if i > end {
		i = end // the caller resumed inside the final, overlapping vector
	}
	for {
		m := load(base[0], i).Equal(anchor[0]).
			And(load(base[1], i).Equal(anchor[1]))
		if k > 2 {
			m = m.And(load(base[2], i).Equal(anchor[2])).
				And(load(base[3], i).Equal(anchor[3]))
		}
		for cand := m.ToBits(); cand != 0; cand &= cand - 1 {
			j := i + bits.TrailingZeros32(cand)
			if j > last {
				break // candidates past last are not real; they sort highest
			}
			if string(s[j:j+n]) == string(sep) {
				return j, 0
			}
			credit -= cost
			if credit < 0 {
				// Give up here rather than after the vector: with a long sep,
				// one failed verification can cost more than the whole scan.
				if j == last {
					return -1, 0
				}
				return -2, j + 1
			}
		}
		credit++

		if i == end {
			return -1, 0
		}
		i += vlen
		if i > end {
			i = end // final vector, overlapping the previous one
		}
	}
}

// load returns the vlen bytes of s at offset i, where p addresses s.
// The caller must ensure that i+vlen <= len(s).
func load(p unsafe.Pointer, i int) archsimd.Uint8x32 {
	return archsimd.LoadUint8x32Array((*[vlen]byte)(unsafe.Add(p, i)))
}
