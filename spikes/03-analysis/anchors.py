"""Local beat anchors: where the beats really are in a track's intro and outro.

A single constant grid per track is often 25-50 ms off at one end (Mixxx rounds BPM, live tempo
drifts), but a transition only needs A's outro and B's intro to be right. So for each region we
search a local BPM (+-1 % around a starting BPM, 0.02 % steps) and phase (1 ms steps) that best
line up with kick-drum onsets, and store (bpm, beat time) for that region.

Onsets: 40-160 Hz band -> analytic amplitude envelope (5 ms) -> positive slope, at 1 kHz.
KICK_BIAS (calibrated on synthetic kicks, see `python anchors.py --selftest`) is subtracted.

usage: anchors.py <file> <bpm> <cue_in> <cue_out>   -> JSON {"intro": {...}, "outro": {...}}
       anchors.py --selftest
"""
import json, subprocess, sys
import numpy as np

SR, HOP, WIN = 44100, 44, 30.0
ENV_SR = SR / HOP  # 1002.27 Hz: must be exact, a rounded 1000 skews every time by 0.23 %
KICK_BIAS = 0.0  # seconds; set from --selftest


def decode(path):
    raw = subprocess.run(["ffmpeg", "-v", "error", "-i", path, "-f", "f32le", "-ac", "1", "-ar", str(SR), "-"],
                         capture_output=True, check=True).stdout
    return np.frombuffer(raw, dtype=np.float32)


def kick_onsets(x):
    """Onset strength of the kick band, sampled at ENV_SR: rising slope of the band's amplitude envelope.
    Analytic-signal magnitude (no 2f ripple like squared energy), linear (log amplifies noise)."""
    X = np.fft.rfft(x)
    f = np.fft.rfftfreq(len(x), 1 / SR)
    X[(f < 40) | (f > 160)] = 0
    full = np.zeros(len(x), dtype=complex)  # analytic signal: double positive freqs, drop negative
    full[: len(X)] = X
    full[1: len(X)] *= 2
    amp = np.abs(np.fft.ifft(full))
    amp = amp[: len(amp) // HOP * HOP].reshape(-1, HOP).mean(axis=1)
    amp = np.convolve(amp, np.ones(5) / 5, "same")  # 5 ms
    return np.maximum(np.diff(amp, prepend=amp[0]), 0)


def anchor(x, bpm0, t0, t1):
    """Best local (bpm, beat_time) in [t0, t1] (track seconds), plus a confidence ratio."""
    seg = x[int(t0 * SR): int(t1 * SR)]
    env = kick_onsets(seg)
    n = len(env)
    best = (-1, None, None)
    for bpm in bpm0 * (1 + np.arange(-0.01, 0.0101, 0.0002)):
        period = 60 / bpm
        k = np.arange(int((n / ENV_SR) / period))
        phases = np.arange(0, period, 1 / ENV_SR)
        idx = np.round((phases[:, None] + k[None, :] * period) * ENV_SR).astype(int)
        idx = idx[:, idx[-1] < n] if idx.size else idx
        score = env[np.clip(idx, 0, n - 1)].mean(axis=1)
        i = int(np.argmax(score))
        if score[i] > best[0]:
            best = (score[i], bpm, phases[i], score.mean())
    score, bpm, phase, mean = best
    period = 60 / bpm
    # The search's score surface is flat in BPM (onset peaks are tens of ms wide), so refine:
    # pick discrete kick onsets, assign each to its nearest grid beat, least-squares fit the grid.
    thr = env.mean() + 2 * env.std()
    peaks = np.flatnonzero((env[1:-1] > thr) & (env[1:-1] >= env[:-2]) & (env[1:-1] > env[2:])) + 1
    onsets = []
    for p in peaks / ENV_SR:
        if not onsets or p - onsets[-1] > 0.3 * period:
            onsets.append(p)
    onsets = np.array(onsets)
    for _ in range(3):
        k = np.round((onsets - phase) / period)
        on = np.abs(onsets - (phase + k * period)) < 0.15 * period
        if on.sum() < 8:
            break
        period, phase = np.polyfit(k[on], onsets[on], 1)
    bpm = 60 / period
    mid = (t1 - t0) / 2
    beat = t0 + phase + round((mid - phase) / period) * period - KICK_BIAS  # a beat near the window center
    return {"bpm": round(float(bpm), 4), "beat": round(float(beat), 4), "conf": round(float(score / (mean + 1e-9)), 2)}


def anchors(path, bpm, cue_in, cue_out):
    x = decode(path)
    cue_out = min(cue_out, len(x) / SR)
    return {"intro": anchor(x, bpm, cue_in, min(cue_in + WIN, cue_out)),
            "outro": anchor(x, bpm, max(cue_in, cue_out - WIN), cue_out)}


def selftest():
    """Synthetic kicks (60 Hz, 120 ms decay) at known times with a slightly off starting BPM."""
    rng = np.random.default_rng(0)
    true_bpm, first = 127.7, 0.613
    x = 0.02 * rng.standard_normal(SR * 70).astype(np.float32)
    burst = np.arange(int(0.25 * SR)) / SR
    kick = (0.8 * np.exp(-burst / 0.12) * np.sin(2 * np.pi * 60 * burst)).astype(np.float32)
    beats = first + np.arange(200) * 60 / true_bpm
    for b in beats[beats < 69]:
        i = int(round(b * SR)); x[i: i + len(kick)] += kick[: len(x) - i]
    for name, t0 in (("intro", 0.0), ("outro", 39.0)):
        a = anchor(x, 128.0, t0, t0 + WIN)
        err = (a["beat"] - beats[np.argmin(np.abs(beats - a["beat"]))]) * 1000
        print(f"{name}: bpm {a['bpm']} (true {true_bpm}), beat error {err:+.1f} ms, conf {a['conf']}")
        assert abs(a["bpm"] - true_bpm) < 0.05 and abs(err) < 3, "anchor selftest failed"
    print("selftest ok")


if __name__ == "__main__":
    if sys.argv[1] == "--selftest":
        selftest()
    else:
        print(json.dumps(anchors(sys.argv[1], *map(float, sys.argv[2:5]))))
