"""Generate synthetic test tracks with exact, known beat grids.

Each track: silence, then a click on every beat plus a steady sine tone.
Track A is left channel only (440 Hz tone), track B right channel only (660 Hz tone),
so analyze.py can separate the two tracks in the mixed output and check their pitch.

usage: python gen.py <outdir> [bpm_a bpm_b first_beat_a first_beat_b]
"""
import json, sys, wave
import numpy as np

SR = 44100


def track(bpm, first_beat, length, click_hz, tone_hz):
    n = int(length * SR)
    t = np.arange(n) / SR
    out = 0.15 * np.sin(2 * np.pi * tone_hz * t)
    out[: int(first_beat * SR)] = 0  # leading silence before first beat
    period = 60.0 / bpm
    burst = int(0.015 * SR)
    env = np.exp(-np.arange(burst) / (0.003 * SR))
    click = 0.8 * env * np.sin(2 * np.pi * click_hz * np.arange(burst) / SR)
    beats = []
    b = first_beat
    while b + 0.02 < length - 1.0:  # leave 1 s trailing silence
        i = int(round(b * SR))
        out[i : i + burst] += click
        beats.append(b)
        b += period
    out[int((length - 1.0) * SR) :] = 0
    return out, beats


def write_wav(path, mono, channel):
    pcm = (np.clip(mono, -1, 1) * 32767).astype("<i2")
    stereo = np.zeros((len(pcm), 2), dtype="<i2")
    stereo[:, channel] = pcm
    with wave.open(path, "wb") as w:
        w.setnchannels(2)
        w.setsampwidth(2)
        w.setframerate(SR)
        w.writeframes(stereo.tobytes())


if __name__ == "__main__":
    outdir = sys.argv[1]
    ba, bb, fa, fb_ = (float(v) for v in (sys.argv[2:6] or (138, 142, 0.5, 0.3)))
    meta = {}
    for ch, (name, bpm, fb, click, tone) in enumerate([("a", ba, fa, 3000, 440), ("b", bb, fb_, 3000, 660)]):
        audio, beats = track(bpm, fb, 40.0, click, tone)
        write_wav(f"{outdir}/{name}.wav", audio, ch)
        meta[name] = {"bpm": bpm, "first_beat": fb, "tone": tone, "click": click, "beats": beats}
    with open(f"{outdir}/tracks.json", "w") as f:
        json.dump(meta, f)
    print("wrote", outdir)
