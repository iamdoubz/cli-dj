#!/bin/sh
# Real-time validation matrix: 4 BPM scenarios (in parallel) x 5 formats.
# usage: matrix.sh <scratch_dir> [latency]
S="$1"; LAT="${2:-0.04}"; D="$(cd "$(dirname "$0")" && pwd)"
i=0
for sc in "138 142 0.5 0.3" "142 138 0.37 1.13" "126 130.5 2.011 0.0417" "174 172 0.9 0.25"; do
  i=$((i+1)); W="$S/m$i"; mkdir -p "$W"
  (
    python "$D/gen.py" "$W" $sc >/dev/null; python "$D/plan.py" "$W" 16 >/dev/null
    cd "$W" && for x in a b; do
      ffmpeg -loglevel error -y -i $x.wav -b:a 192k $x.mp3
      ffmpeg -loglevel error -y -i $x.wav -c:a aac -b:a 192k $x.m4a
      ffmpeg -loglevel error -y -i $x.wav -c:a libopus -b:a 128k $x.opus
      ffmpeg -loglevel error -y -i $x.wav $x.flac
    done
    for e in wav flac mp3 m4a opus; do
      EXT=$e SYNC=auto sh "$D/run.sh" "$W" soundtouch 0.04 "$LAT" >/dev/null
      printf "%-24s %-5s %s\n" "$sc" "$e" "$(python "$D/analyze.py" "$W/out_decks_soundtouch.wav" 2>&1 | grep RESULT)"
    done > "$W/result.txt"
  ) &
done
wait
cat "$S"/m*/result.txt
