"""Bake-off: clidj analysis (analyze.py) vs Mixxx's values on the same tracks.

usage:
  python bakeoff.py sample  <mixxxdb> <src_prefix> <dst_prefix> <workdir> [per_type]
      pick per_type random analyzed tracks per file type, copy them (read-only source) to workdir,
      write expected.json with Mixxx's bpm / grid offset / key / loudness / cue_in
  python bakeoff.py compare <workdir>
      compare workdir/results.jsonl (analyze.py output) against expected.json

Mixxx reference: qm-tempotracker beat grid (BPM rounded by Mixxx), KeyMap key text, ReplayGain 2.0
ratio (reference -18 LUFS), N60dB cue (first audible sample).
"""
import json, math, os, random, shutil, sqlite3, sys

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "04-mixxx"))
from read_mixxx import beatgrid  # noqa: E402

NOTES = {"C": 0, "C#": 1, "Db": 1, "D": 2, "D#": 3, "Eb": 3, "E": 4, "F": 5, "F#": 6, "Gb": 6,
         "G": 7, "G#": 8, "Ab": 8, "A": 9, "A#": 10, "Bb": 10, "B": 11}


def key_mixxx(k):  # "F#m" / "Eb" -> (pitch class, minor)
    if not k:
        return None
    minor = k.endswith("m")
    return NOTES.get(k[:-1] if minor else k), minor


def key_essentia(k):  # "F# minor" -> (pitch class, minor)
    note, scale = k.split()
    return NOTES.get(note), scale == "minor"


def relative(a, b):  # relative major/minor (same Camelot number) counts as "close"
    (pa, ma), (pb, mb) = a, b
    if ma == mb:
        return False
    minor, major = (pa, pb) if ma else (pb, pa)
    return (minor + 3) % 12 == major


def sample(db_path, src, dst, work, per_type):
    db = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True)
    rows = db.execute("""
        select l.id, l.filetype, l.bpm, l.samplerate, l.channels, l.key, l.replaygain, l.beats, tl.location
        from library l join track_locations tl on tl.id = l.location
        where l.mixxx_deleted = 0 and tl.fs_deleted = 0 and l.beats_version = 'BeatGrid-2.0'
          and tl.location like ? || '%'""", (src,)).fetchall()
    cues = {t: (p, n) for t, p, n in db.execute("select track_id, position, length from cues where type = 8")}
    random.seed(7)
    expected = {}
    for ft in ("flac", "mp3", "m4a"):
        pool = [r for r in rows if r[1] == ft]
        for tid, _, bpm, sr, ch, key, rg, blob, loc in random.sample(pool, min(per_type, len(pool))):
            gbpm, frame = beatgrid(blob)
            name = f"{tid}.{ft}"
            shutil.copyfile(dst + loc[len(src):], os.path.join(work, name))
            cue = cues.get(tid)
            expected[name] = {
                "bpm": gbpm, "grid_offset": frame / sr % (60 / gbpm), "key": key,
                "lufs": -18 - 20 * math.log10(rg) if rg and rg > 0 else None,
                "cue_in": cue[0] / ch / sr if cue else None,
            }
            print("copied", name, flush=True)
    json.dump(expected, open(os.path.join(work, "expected.json"), "w"), indent=1)


def compare(work):
    exp = json.load(open(os.path.join(work, "expected.json")))
    res = {os.path.basename(d["file"]): d for d in map(json.loads, open(os.path.join(work, "results.jsonl")))}
    n = len(res)
    bpm_ok = bpm_oct = 0
    off_err, keys, lufs_err, cue_err, secs = [], {"edma": [0, 0], "bgate": [0, 0], "krumhansl": [0, 0]}, [], [], []
    for name, r in res.items():
        e = exp[name]
        secs.append(r["secs"])
        if r["bpm"] is None:
            continue
        ratio = r["bpm"] / e["bpm"]
        if abs(ratio - 1) < 0.01:
            bpm_ok += 1
            p = 60 / e["bpm"]  # phase difference of the two grids, folded to [-p/2, p/2)
            off_err.append(((r["grid_offset"] - e["grid_offset"] + p / 2) % p - p / 2) * 1000)
        elif min(abs(ratio - 2), abs(ratio - 0.5), abs(ratio - 1.5), abs(ratio - 2 / 3)) < 0.02:
            bpm_oct += 1
        mk = key_mixxx(e["key"])
        if mk and mk[0] is not None:
            for prof, (same, close) in keys.items():
                ek = key_essentia(r["key"][prof])
                keys[prof][0] += ek == mk
                keys[prof][1] += ek == mk or relative(ek, mk)
        if e["lufs"] is not None:
            lufs_err.append(r["lufs"] - e["lufs"])
        if e["cue_in"] is not None and r["cue_in"] is not None:
            cue_err.append((r["cue_in"] - e["cue_in"]) * 1000)

    def stats(xs):
        xs = sorted(xs)
        return f"median {xs[len(xs) // 2]:+.1f}, p10 {xs[len(xs) // 10]:+.1f}, p90 {xs[9 * len(xs) // 10]:+.1f}" if xs else "-"

    print(f"tracks: {n}")
    print(f"BPM within 1% of Mixxx: {bpm_ok}/{n}; half/double/3:2 of Mixxx: {bpm_oct}/{n}")
    print(f"grid offset vs Mixxx (ms, BPM-matched only): {stats(off_err)}; |err|<=20ms: "
          f"{sum(abs(x) <= 20 for x in off_err)}/{len(off_err)}")
    nk = sum(1 for e in (exp[x] for x in res) if key_mixxx(e["key"]) and key_mixxx(e["key"])[0] is not None)
    for prof, (same, close) in keys.items():
        print(f"key {prof:9}: same as Mixxx {same}/{nk}, same or relative major/minor {close}/{nk}")
    print(f"loudness vs Mixxx ReplayGain (LU): {stats(lufs_err)}")
    print(f"cue_in vs Mixxx N60dB cue (ms): {stats(cue_err)}")
    print(f"analysis time per track (s): {stats(secs)}")


if __name__ == "__main__":
    if sys.argv[1] == "sample":
        sample(sys.argv[2], sys.argv[3], sys.argv[4], sys.argv[5], int(sys.argv[6]) if len(sys.argv) > 6 else 50)
    else:
        compare(sys.argv[2])
