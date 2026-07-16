#!/bin/sh
# Post-run comparison of spill-count variants plus wall-clock timing.
# Assumes ~/spillrun/{map.v3,counts.v3,compile.v3} (v3 gate: unavoidable
# call) and ~/spillrun/{map,counts,compile.v4} (v4 gate: any call).
set -e
RUN=$HOME/spillrun
GO=$HOME/spills/bin/go

$GO tool nm $RUN/compile.v3 > $RUN/nm.v3.txt
$RUN/spillreport -map $RUN/map.v3 -nm $RUN/nm.v3.txt -counts "$RUN/counts.v3/c.*" -top 400 > $RUN/report.v3.full.txt 2>&1
$RUN/spillreport -map $RUN/map -nm $RUN/nm.txt -counts "$RUN/counts/c.*" -top 400 > $RUN/report.v4.full.txt 2>&1

echo "=== per-function comparison (top 15 by v3 execs) ==="
for r in v3 v4; do
	awk '/top 400 functions by executed spills/{f=1;next} f&&NF==3{print $3, $1} f&&/===/{exit}' $RUN/report.$r.full.txt > /tmp/fn.$r
done
head -15 /tmp/fn.v3 | while read fn v3c; do
	v4c=$(grep -m1 "^$fn " /tmp/fn.v4 | cut -d" " -f2); echo "$fn v3=$v3c v4=${v4c:-0}"
done

echo "=== timing: interleaved go build -a std x3 each ==="
cd $HOME/spills/src
for i in 1 2 3; do
	for v in v2 v3 v4; do
		cp $RUN/compile.$v $HOME/spills/pkg/tool/linux_amd64/compile
		/usr/bin/time -f "$v run$i wall=%es user=%Us sys=%Ss" $GO build -a std 2>&1 | tail -1
	done
done
cp $RUN/compile.v4 $HOME/spills/pkg/tool/linux_amd64/compile
