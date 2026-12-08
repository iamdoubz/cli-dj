#!/bin/sh
# Stand-in for `clidj next`: cycle through /spike/tracks, emitting annotated URIs.
# Every test track is 45 s with 2 s of silence at both ends; cue points skip it (PLAN.md 8.1).
n=$(cat /tmp/next.n 2>/dev/null || echo 0); echo $((n + 1)) > /tmp/next.n
set -- /spike/tracks/*
i=$((n % $# + 1)); eval f=\${$i}
name=$(basename "$f")
printf 'annotate:title="%s",artist="Spike",album="Phase 0",liq_cue_in="2.",liq_cue_out="%s":%s\n' "$name" "43." "$f"
