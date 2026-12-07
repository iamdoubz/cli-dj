"""Analyze audio files, print one JSON line per file.

usage: analyze.py <file>...
Fields: bpm/grid_offset (essentia RhythmExtractor2013 beats + least-squares grid fit), bpm_aubio, key per profile (essentia KeyExtractor),
lufs (EBU R128 integrated), cue_in/cue_out (first/last sample above -50 dBFS-ish), seconds taken.
"""
import json, subprocess, sys, time
import numpy as np
import essentia.standard as es

def fit_grid(beats, bpm):
    """Fit a constant beat grid (t_k = offset + k * period) through the detected beats by least squares.
    The tracker's own BPM is quantized/biased (seen: 143.02 for a 142.00 track); the fit over a whole
    track is far more precise. Returns (bpm, offset in [0, period)). ponytail: constant grid only;
    tracks with live drummers / tempo changes need a beat map (Mixxx BeatMap) instead."""
    beats = np.asarray(beats)
    if len(beats) < 8 or bpm <= 0:
        return None, None
    period = 60.0 / bpm
    for _ in range(3):  # re-index beats with the refined period, refit
        k = np.round((beats - beats[0]) / period)
        period, start = np.polyfit(k, beats, 1)
        resid = beats - (start + k * period)
        keep = np.abs(resid) < 0.25 * period  # drop beats the tracker invented off-grid
        if keep.sum() >= 8:
            period, start = np.polyfit(k[keep], beats[keep], 1)
    return round(60.0 / period, 3), round(float(start % period), 4)


for path in sys.argv[1:]:
    t0 = time.time()
    # Decode with ffmpeg (same decoder Liquidsoap uses) so every tool sees identical samples.
    raw = subprocess.run(["ffmpeg", "-v", "error", "-i", path, "-f", "f32le", "-ac", "2", "-ar", "44100", "-"],
                         capture_output=True, check=True).stdout
    stereo = np.frombuffer(raw, dtype=np.float32).reshape(-1, 2)
    audio = np.ascontiguousarray(stereo.mean(axis=1))
    bpm, beats, conf, _, _ = es.RhythmExtractor2013(method="multifeature")(audio)
    fit = fit_grid(beats, bpm)
    keys = {}
    for profile in ("edma", "bgate", "krumhansl"):
        k, scale, strength = es.KeyExtractor(profileType=profile)(audio)
        keys[profile] = f"{k} {scale}"
    _, _, lufs, _ = es.LoudnessEBUR128(sampleRate=44100)(np.ascontiguousarray(stereo))
    loud = np.flatnonzero(np.abs(audio) > 0.003)
    aubio = subprocess.run(["aubio", "tempo", "-i", path], capture_output=True, text=True).stdout.split()
    print(json.dumps({
        "file": path, "bpm_raw": round(float(bpm), 2), "bpm": fit[0], "grid_offset": fit[1],
        "beat_conf": round(float(conf), 2), "bpm_aubio": float(aubio[0]) if aubio else None, "key": keys,
        "lufs": round(float(lufs), 1), "cue_in": round(loud[0] / 44100, 3) if len(loud) else None,
        "cue_out": round(loud[-1] / 44100, 3) if len(loud) else None, "secs": round(time.time() - t0, 1),
    }), flush=True)
