// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package bytealg

// IndexSIMDEnabled reports whether this platform has SIMD substring search.
// Callers should test it first, so that where it is false the whole call
// folds away at compile time.
const IndexSIMDEnabled = indexSIMDEnabled

// IndexSIMDMinSep and IndexSIMDMinLen are the minimum len(sep) and minimum
// len(s)-len(sep) for which IndexSIMD may be called.
const (
	IndexSIMDMinSep = indexSIMDMinSep
	IndexSIMDMinLen = indexSIMDMinLen
)

// IndexSIMD searches s for the first occurrence of sep, using SIMD
// comparisons against a few "anchor" bytes of sep to filter candidate
// offsets, then verifying survivors with a scalar comparison.
//
// It returns index >= 0 if sep occurs first at that offset in s, and
// index == -1 if sep does not occur in s at all. In both cases the search
// is complete and resume is zero.
//
// It returns index == -2 if it abandoned the search because sep's anchor
// bytes were not selective enough for s, so that verifying candidates was
// costing more than the scan was saving. In that case sep does not occur in
// s[:resume+len(sep)-1], and the caller must search s[resume:] with an
// algorithm that has a better worst case, such as [IndexRabinKarp]. resume
// satisfies 0 <= resume <= len(s)-len(sep).
//
// Callers must ensure that IndexSIMDEnabled is true, that
// len(sep) >= IndexSIMDMinSep, and that len(s)-len(sep) >= IndexSIMDMinLen.
func IndexSIMD[T string | []byte](s, sep T) (index, resume int) {
	return indexSIMD(s, sep)
}
