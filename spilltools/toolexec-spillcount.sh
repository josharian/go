#!/bin/sh
# toolexec wrapper: runs the Go compiler under the DynamoRIO spillcount
# client so that every compile invocation during a 'go build' is counted.
#
# Usage:
#   SPILL_PCS=... SPILL_OUT=... DRRUN=~/dynamorio/bin64/drrun \
#     go build -a -toolexec /path/to/toolexec-spillcount.sh std
#
# Only the compiler proper is instrumented; other tools (asm, link, etc.)
# run natively. GODEBUG=asyncpreemptoff=1 avoids stressing DynamoRIO's
# signal handling with Go's async-preemption SIGURGs.
case "$1" in
*/compile)
	GODEBUG=asyncpreemptoff=1 \
	exec "${DRRUN:?set DRRUN to path of drrun}" -disable_traces \
		-c "${SPILL_CLIENT:?set SPILL_CLIENT to path of libspillcount.so}" -- "$@"
	;;
*)
	exec "$@"
	;;
esac
