// asmcheck

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package codegen

// Package-level variables that are provably never written are placed
// in read-only memory, and loads of their elements at constant indices
// fold to constants.

var constTable = [4]uint32{0xd76aa478, 0xe8c7b756, 0x242070db, 0xc1bdceee}

func readConstTable() uint32 {
	// riscv64:-`MOVWU` -`constTable`
	// amd64:-`MOVL .*constTable`
	return constTable[1]
}

// A variable that is written must stay writable.

var mutableTable = [4]uint32{1, 2, 3, 4}

func writeMutableTable(i int, v uint32) {
	mutableTable[i] = v
}

func readMutableTable() uint32 {
	// riscv64:`MOVWU .*mutableTable`
	return mutableTable[2]
}
