"""Measure a rendered beatmatch transition.

- phase: offset between each B click (right channel) and the nearest A click (left channel) while both play
- tempo: inter-click interval of A and B at start/end of the transition, and of B afterwards
- pitch: dominant frequency of A's tone (440 Hz) and B's tone (660 Hz) mid-transition (keylock check)

usage: python analyze.py <out.wav>
exit 1 if phase error > 10 ms or pitch drift > 0.5 %
"""
import sys, wave
import numpy as np

SR = 44100


def load(path):
    with wave.open(path) as w:
        assert w.getframerate() == SR, w.getframerate()
        x = np.frombuffer(w.readframes(w.getnframes()), dtype="<i2").reshape(-1, w.getnchannels())
    return x.astype(float) / 32768


def band(x, lo, hi):
    X = np.fft.rfft(x)
    f = np.fft.rfftfreq(len(x), 1 / SR)
    X[(f < lo) | (f > hi)] = 0
    return np.fft.irfft(X, len(x))


def onsets(x, lo, hi):
    env = np.abs(band(x, lo, hi))
    env = np.convolve(env, np.ones(44) / 44, mode="same")  # 1 ms smoothing
    thr = 0.03 * env.max()  # low: A's clicks fade out during the transition
    up = np.flatnonzero((env[1:] > thr) & (env[:-1] <= thr)) / SR
    out = []
    for t in up:
        if not out or t - out[-1] > 0.25:  # refractory, < half a beat
            out.append(t)
    return np.array(out)


def peak_freq(x, near, t0, t1):
    seg = x[int(t0 * SR) : int(t1 * SR)] * np.hanning(int(t1 * SR) - int(t0 * SR))
    X = np.abs(np.fft.rfft(seg, 8 * len(seg)))
    f = np.fft.rfftfreq(8 * len(seg), 1 / SR)
    m = (f > near * 0.9) & (f < near * 1.1)
    return f[m][np.argmax(X[m])]


xy = load(sys.argv[1])
xa, xb = xy[:, 0], xy[:, 1]
a = onsets(xa, 1500, 6000)  # clicks are 3 kHz; band removes the tones
b = onsets(xb, 1500, 6000)
assert len(b) > 4, "no B clicks found"
b0 = b[0]
both = b[b < a[-1] + 0.05][1:]  # B clicks while A still plays; skip the first, it sits on B's mute->unmute edge
diffs = np.array([1000 * (t - a[np.argmin(np.abs(a - t))]) for t in both])
print(f"B starts at {b0:.3f}s, A last click {a[-1]:.3f}s, overlap clicks: {len(both)}")
print("phase B-A (ms):", np.round(diffs, 1).tolist())

ia = np.diff(a[a >= b0 - 0.01])
ib = np.diff(b)
print(f"A bpm during ramp: start {60 / ia[0]:.2f} end {60 / ia[-1]:.2f}")
print(f"B bpm: start {60 / ib[0]:.2f}, end of ramp {60 / ib[(len(both) + 1) - 2]:.2f}, after {60 / np.median(ib[(len(both) + 1) + 2:]):.2f}")
print(f"B after-ramp interval jitter (ms): {1000 * np.std(ib[(len(both) + 1) + 2:]):.2f}")

mid0, mid1 = b0 + 1.0, b0 + 3.0
fa, fb = peak_freq(xa, 440, mid0, mid1), peak_freq(xb, 660, mid0, mid1)
print(f"pitch mid-transition: A {fa:.1f} Hz (440), B {fb:.1f} Hz (660)")

worst = np.abs(diffs).max()
drift = max(abs(fa / 440 - 1), abs(fb / 660 - 1)) * 100
print(f"RESULT worst phase {worst:.1f} ms, pitch drift {drift:.2f} %")
sys.exit(0 if worst <= 10 and drift <= 0.5 else 1)
