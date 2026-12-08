#!/bin/sh
# usage: run.sh <workdir> <mode> [frame_duration] [latency]   (run gen.py + plan.py first)
W="$1"; rm -f "$W"/out_decks_*.wav; cp "$(dirname "$0")/decks.liq" "$W/"
MSYS_NO_PATHCONV=1 docker run --rm -e STRETCH="$2" -e FRAME="${3:-0.04}" -e LATENCY="${4:-0}" -e EXT="${EXT:-wav}" -e SYNC="${SYNC:-none}" -e EXT_A="${EXT_A:-${EXT:-wav}}" -e EXT_B="${EXT_B:-${EXT:-wav}}" \
  -v "$(cygpath -w "$W" 2>/dev/null || echo "$W"):/work" \
  --entrypoint liquidsoap savonet/liquidsoap:v2.4.7 /work/decks.liq 2>&1 | grep -E 'clidj|rror' | grep -v bitstream | cut -c1-240
