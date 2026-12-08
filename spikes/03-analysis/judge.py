"""Judge beat grids against the audio itself, so neither Mixxx nor clidj's analysis is the reference.

For each track and each grid (Mixxx's, clidj's), in the first and last 60 s of audible music (where
transitions happen): build a spectral-flux onset envelope, then find the shift d (+-period/2, 1 ms
steps) that maximizes the summed onset strength at the grid's beat times. |d| is how far that grid
sits from the beats the audio actually has in that window. A good grid has |d| small in both windows.

usage: judge.py <expected.json> <results.jsonl> <audio_dir> [names...]   -> one JSON line per track
"""
import json, os, subprocess, sys
import numpy as np

SR, HOP, N = 44100, 256, 1024  # 5.8 ms hop


def flux(audio):
    frames = np.lib.stride_tricks.sliding_window_view(audio, N)[::HOP] * np.hanning(N)
    mag = np.log1p(np.abs(np.fft.rfft(frames, axis=1)))
    f = np.maximum(np.diff(mag, axis=0), 0).sum(axis=1)
    return np.concatenate([[0], f - np.convolve(f, np.ones(64) / 64, "same")]).clip(0)  # local mean removed


def phase_error(audio, bpm, offset, t0, t1):
    """Shift (ms) of this grid vs the onsets in [t0, t1]; also the alignment gain at the best shift.
    The onset envelope covers only the window (+1 s margin), keeping memory small."""
    m0 = max(0.0, t0 - 1)
    env = flux(audio[int(m0 * SR): int((t1 + 1) * SR)])
    t0, t1, offset = t0 - m0, t1 - m0, offset - m0
    period = 60 / bpm
    k0 = np.ceil((t0 - offset) / period)
    beats = offset + period * np.arange(k0, k0 + int((t1 - t0) / period))
    shifts = np.arange(-period / 2, period / 2, 0.001)
    t = beats[None, :] + shifts[:, None]
    idx = np.clip(np.round(t * SR / HOP).astype(int), 0, len(env) - 1)
    score = env[idx].sum(axis=1)
    best = shifts[np.argmax(score)]
    return round(best * 1000, 1), round(float(score.max() / (score.mean() + 1e-9)), 2)


exp = json.load(open(sys.argv[1]))
res = {os.path.basename(d["file"]): d for d in map(json.loads, open(sys.argv[2]))}
for name in sys.argv[4:] or sorted(res):
    e, r = exp[name], res[name]
    raw = subprocess.run(["ffmpeg", "-v", "error", "-i", os.path.join(sys.argv[3], name), "-f", "f32le",
                          "-ac", "1", "-ar", str(SR), "-"], capture_output=True, check=True).stdout
    audio = np.frombuffer(raw, dtype=np.float32)
    dur = len(audio) / SR
    start = e["cue_in"] or 0
    windows = {"intro": (start + 2, min(start + 62, dur)), "outro": (max(start, dur - 62), dur - 2)}
    out = {"file": name}
    for who, bpm, off in (("mixxx", e["bpm"], e["grid_offset"]), ("clidj", r["bpm"], r["grid_offset"])):
        if bpm:
            out[who] = {w: phase_error(audio, bpm, off, *span) for w, span in windows.items()}
    print(json.dumps(out), flush=True)
