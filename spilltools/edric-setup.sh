#!/bin/sh
# Produce, on edric, a cmd/compile binary with spill maps, installed as
# the toolchain's compile tool, plus the derived nm/pcs files that the
# DynamoRIO spillcount client and spillreport consume.
set -ex

RUN=$HOME/spillrun
GOROOT=$HOME/spills
GO=$GOROOT/bin/go

mkdir -p $RUN/map $RUN/counts

# Build cmd/compile with spill maps for every package in it.
cd $GOROOT/src
GOSPILLDIR=$RUN/map $GO build -a -o $RUN/compile cmd/compile
file $RUN/compile

# Install as the toolchain compiler so toolexec-wrapped builds execute
# exactly this binary.
cp $RUN/compile $GOROOT/pkg/tool/linux_amd64/compile

$GO tool nm $RUN/compile > $RUN/nm.txt

cd $GOROOT/spilltools
$GO build -o $RUN/spillreport ./spillreport

$RUN/spillreport -map $RUN/map -nm $RUN/nm.txt -emitpcs > $RUN/pcs.txt
wc -l $RUN/pcs.txt
