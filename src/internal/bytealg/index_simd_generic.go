// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !(goexperiment.simd && amd64)

package bytealg

// This platform has no SIMD substring search.
const (
	indexSIMDEnabled = false
	indexSIMDMinSep  = 0
	indexSIMDMinLen  = 0
)

func indexSIMD[T string | []byte](s, sep T) (index, resume int) {
	panic("bytealg: SIMD substring search is unavailable")
}
