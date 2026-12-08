"""Render real-track beatmatched transitions for a blind listening test.

Each pair (A -> B, BPMs within 4 %) is rendered twice through decks.liq: once on clidj's local
anchors (A's outro, B's intro) and once on Mixxx's single grid. The clips are labelled X/Y at
random; the answer key goes to key.json, so listen before you open it.

Both tracks are cut to WAV around the transition with ffmpeg's sample-accurate atrim and set to
-14 LUFS, so the spike's offline render is exact. (In clidj the decks play the original files.)

usage: real.py <bakeoff_dir> <out_dir> [pairs=8]
"""
import json, os, random, subprocess, sys

HERE = os.path.dirname(os.path.abspath(__file__))
N, LEAD, PRE = 32, 15.0, 2.0  # ramp beats; A seconds before the ramp; B seconds before its target beat
W, OUT = sys.argv[1], sys.argv[2]
exp = json.load(open(f"{W}/expected.json"))
anc = {d["file"]: d for d in map(json.loads, open(f"{W}/anchors.jsonl"))}


def dur(f):
    return float(subprocess.run(["ffprobe", "-v", "error", "-show_entries", "format=duration", "-of", "csv=p=0",
                                 f], capture_output=True, text=True).stdout)


def cut(src, dst, start, end, lufs):
    subprocess.run(["ffmpeg", "-v", "error", "-y", "-i", src, "-af",
                    f"atrim=start={start}:end={end},asetpts=N/SR/TB,volume={-14 - lufs:.2f}dB",
                    "-ac", "2", "-ar", "44100", dst], check=True)


def grids(name):
    e, a = exp[name], anc[name]
    return {"anchors": ((a["outro"]["bpm"], a["outro"]["beat"]), (a["intro"]["bpm"], a["intro"]["beat"])),
            "mixxx": ((e["bpm"], e["grid_offset"]), (e["bpm"], e["grid_offset"]))}


def render(a, b, src, clip):
    (bpm_a, beat_a), _ = grids(a)[src]
    _, (bpm_b, beat_b) = grids(b)[src]
    pa, pb = 60 / bpm_a, 60 / bpm_b
    end_a = dur(f"{W}/{a}") - 5
    start_a = beat_a + ((end_a - N * pa - beat_a) // pa) * pa        # last beat that fits the ramp
    target_b = beat_b + -((beat_b - max(exp[b]["cue_in"] or 0, PRE)) // pb) * pb  # first beat after cue_in
    L = N * 60 / ((bpm_a + bpm_b) / 2)
    work = f"{OUT}/work_{clip}"
    os.makedirs(work, exist_ok=True)
    cut(f"{W}/{a}", f"{work}/a.wav", start_a - LEAD, start_a + N * pa + 0.5, exp[a]["lufs"])
    cut(f"{W}/{b}", f"{work}/b.wav", target_b - PRE, target_b + L + 25, exp[b]["lufs"])
    json.dump({"bpm_a": bpm_a, "bpm_b": bpm_b, "L": L, "start_a": LEAD, "cue_out_a": LEAD + N * pa,
               "target_b": PRE}, open(f"{work}/plan.json", "w", newline="\n"))
    subprocess.run(["sh", f"{HERE}/run.sh", work, "soundtouch", "0.04", "0.04"], check=True)
    subprocess.run(["ffmpeg", "-v", "error", "-y", "-i", f"{work}/out_decks_soundtouch.wav", "-b:a", "192k",
                    f"{OUT}/{clip}.mp3"], check=True)


def off(name, w, i):  # anchors vs Mixxx in that window, in beats (folded)
    e = exp[name]; p = 60 / e["bpm"]
    return abs(((anc[name][w]["beat"] - e["grid_offset"]) / p + 0.5) % 1 - 0.5)


rng = random.Random(7)
ok = [n for n in anc if exp[n]["bpm"] and min(anc[n]["intro"]["conf"], anc[n]["outro"]["conf"]) >= 2.5]
pairs, used = [], set()
for a in rng.sample(ok, len(ok)):
    for b in rng.sample(ok, len(ok)):
        if a != b and not {a, b} & used and abs(exp[a]["bpm"] / exp[b]["bpm"] - 1) <= 0.04 \
                and max(off(a, "outro", 0), off(b, "intro", 0)) > 0.1:  # the two grids disagree: informative
            pairs.append((a, b)); used |= {a, b}; break
    if len(pairs) == int(sys.argv[3] if len(sys.argv) > 3 else 8):
        break
os.makedirs(OUT, exist_ok=True)
key = {}
for i, (a, b) in enumerate(pairs, 1):
    order = rng.sample(["anchors", "mixxx"], 2)
    for label, src in zip("XY", order):
        render(a, b, src, f"pair{i:02d}_{label}")
    key[f"pair{i:02d}"] = {"X": order[0], "Y": order[1], "a": a, "b": b,
                           "bpm": [round(exp[a]["bpm"], 2), round(exp[b]["bpm"], 2)]}
    print(f"pair{i:02d}: {a} ({exp[a]['bpm']:.1f}) -> {b} ({exp[b]['bpm']:.1f})", flush=True)
json.dump(key, open(f"{OUT}/key.json", "w"), indent=1)
