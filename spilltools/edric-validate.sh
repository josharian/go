#!/bin/sh
# End-to-end validation of the spill-counting pipeline on a tiny binary
# with predictable dynamic counts: spilly's loop body runs exactly 100
# times, so its in-loop spill sites must count ~100 (the rotated loop
# structure may shift a site by one iteration), and entry/exit sites
# count once per call.
set -ex

RUN=$HOME/spillrun
GOROOT=$HOME/spills
GO=$GOROOT/bin/go
DR=$(ls -d $HOME/spilltools/DynamoRIO-Linux-*)
CLIENT=$HOME/spilltools/build/libspillcount.so

mkdir -p $RUN/val/map
cd $RUN/val
cat > go.mod <<'EOF'
module spillval

go 1.24
EOF
cat > main.go <<'EOF'
package main

//go:noinline
func spilly(a, b, c, d, e, f, g, h, i, j, k, l, m, n, o, p int) int {
	s := 0
	for x := 0; x < 100; x++ {
		s += a*b + c*d + e*f + g*h + i*j + k*l + m*n + o*p + s*s
		a++
		b++
		c++
		d++
		e++
		f++
		g++
		h++
		i++
		j++
		k++
		l++
		m++
		n++
		o++
		p++
	}
	return s
}

func main() {
	println(spilly(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16))
}
EOF

# -a so every package (incl. runtime) is recompiled with GOSPILLDIR set,
# giving a complete map for the whole binary.
GOSPILLDIR=$RUN/val/map $GO build -a -o spilly .
$GO tool nm spilly > nm.txt
$RUN/spillreport -map map -nm nm.txt -emitpcs > pcs.txt
wc -l pcs.txt

rm -f counts.*
SPILL_PCS=$PWD/pcs.txt SPILL_OUT=$PWD/counts GODEBUG=asyncpreemptoff=1 \
	$DR/bin64/drrun -disable_traces -c $CLIENT -- ./spilly

$RUN/spillreport -map map -nm nm.txt -counts 'counts.*' -top 60
