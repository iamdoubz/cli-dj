#!/bin/sh
# usage: gen-tracks.sh <dir>   Synthetic 45 s tracks (2 s silence at each end), one per format.
D="$1"; mkdir -p "$D"; i=0
for spec in "mp3:-b:a 192k" "flac:" "m4a:-c:a aac -b:a 192k" "opus:-c:a libopus -b:a 128k" "wav:"; do
  ext=${spec%%:*}; args=${spec#*:}; i=$((i + 1)); f=$((110 * i + 110))
  ffmpeg -loglevel error -y -f lavfi -i "aevalsrc='if(between(t,2,43),0.4*sin(2*PI*$f*t)*lt(mod(t,0.5),0.12)+0.1*sin(2*PI*$((f * 3 / 2))*t),0)|if(between(t,2,43),0.4*sin(2*PI*$f*t)*lt(mod(t,0.5),0.12)+0.1*sin(2*PI*$((f * 3 / 2))*t),0)':s=44100:d=45" $args "$D/track$i.$ext"
done
ls "$D"
