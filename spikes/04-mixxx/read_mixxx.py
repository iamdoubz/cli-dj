"""Spike 04: read a Mixxx library (read-only) and decode what clidj imports.

usage: python read_mixxx.py <mixxxdb.sqlite> [n_samples]

Beat grids are protobuf blobs (Mixxx src/proto/beats.proto). Only the fields we need are decoded,
with a tiny hand-written protobuf reader (no dependency):
  BeatGrid { Bpm bpm = 1; Beat first_beat = 2; }   Bpm { double bpm = 1; }   Beat { int32 frame_position = 1; }
  BeatMap  { repeated Beat beat = 1; }
Cue types (Mixxx CueType): 1 hotcue, 2 main cue, 6 intro, 7 outro, 8 N60dB sound (first/last audible).
Positions in `cues` are in samples (frames * channels), positions in beats blobs are in frames.
"""
import sqlite3, struct, sys


def fields(buf):
    """Yield (field_number, wire_type, value) from a protobuf message."""
    i = 0
    while i < len(buf):
        key, i = varint(buf, i)
        num, wt = key >> 3, key & 7
        if wt == 0:
            v, i = varint(buf, i)
        elif wt == 1:
            v = struct.unpack_from("<d", buf, i)[0]; i += 8
        elif wt == 2:
            n, i = varint(buf, i); v = buf[i:i + n]; i += n
        elif wt == 5:
            v = struct.unpack_from("<f", buf, i)[0]; i += 4
        else:
            raise ValueError(f"wire type {wt}")
        yield num, wt, v


def varint(buf, i):
    shift = result = 0
    while True:
        b = buf[i]; i += 1
        result |= (b & 0x7F) << shift
        if not b & 0x80:
            return result, i
        shift += 7


def beatgrid(blob):
    """-> (bpm, first_beat_frame)"""
    bpm = first = None
    for num, _, v in fields(blob):
        if num == 1:
            bpm = next((x for n, _, x in fields(v) if n == 1), None)
        elif num == 2:
            first = next((x for n, _, x in fields(v) if n == 1), 0)
            if first >= 1 << 63:  # int32 varints are sign-extended to 64 bits: first beat before 0
                first -= 1 << 64
    return bpm, first


if __name__ == "__main__":
    db = sqlite3.connect(f"file:{sys.argv[1]}?mode=ro", uri=True)
    n = int(sys.argv[2]) if len(sys.argv) > 2 else 5
    rows = db.execute("""
        select l.id, l.bpm, l.samplerate, l.channels, l.duration, l.key, l.replaygain, l.beats, tl.location
        from library l join track_locations tl on tl.id = l.location
        where l.mixxx_deleted = 0 and tl.fs_deleted = 0 and l.beats_version = 'BeatGrid-2.0'
    """).fetchall()
    bad = 0
    for tid, bpm, sr, ch, dur, key, rg, blob, loc in rows:
        gbpm, frame = beatgrid(blob)
        if gbpm is None or abs(gbpm - bpm) > 0.01 or frame is None or not -60 / gbpm < frame / sr < dur:
            bad += 1
    print(f"{len(rows)} beat grids decoded, {bad} inconsistent with library.bpm/duration")

    cues = {}
    for tid, typ, pos, length in db.execute("select track_id, type, position, length from cues where type in (6,7,8)"):
        cues.setdefault(tid, {})[typ] = (pos, length)
    for tid, bpm, sr, ch, dur, key, rg, blob, loc in rows[:n]:
        gbpm, frame = beatgrid(blob)
        c = cues.get(tid, {})
        snd = c.get(8)
        cue_in = snd[0] / ch / sr if snd else None              # samples -> seconds
        cue_out = (snd[0] + snd[1]) / ch / sr if snd else None
        print(f"#{tid} bpm={gbpm:.3f} grid_offset={frame / sr % (60 / gbpm):.4f}s key={key} rg={rg:.3f} "
              f"cue_in={cue_in and round(cue_in, 3)} cue_out={cue_out and round(cue_out, 3)} dur={dur:.1f} "
              f"...{loc[-40:]}")
