"""clidj analyzer worker: fills in what clidj's database is missing, one track at a time.

Runs beside the daemon (own container or systemd unit) and writes straight into clidj.db (SQLite WAL).
It never overwrites a value that's already there, so Mixxx imports stay as they are: imported tracks
only get the beat anchors (and loudness/cues if Mixxx had none). Everything else gets the full set:

  bpm          Essentia RhythmExtractor2013 beats, least-squares constant-grid fit
  key          Essentia KeyExtractor, "bgate" profile (best match to Mixxx in the Phase 0 bake-off)
  lufs         EBU R128 integrated loudness (ffmpeg ebur128, same decode pass)
  cue_in/out   first/last sample above -50 dBFS
  intro_*/outro_*  local beat anchors (bpm, beat time) on kick onsets in the first/last 30 s of music

Order: tracks without loudness first (they play at the wrong level until analyzed), then by id.
Bump VERSION to make the worker redo every track (it fills only empty values, except anchors).

ANALYZE_HOURS (env): when to work, local time (TZ). Unset = always, "0-5" = 00:00 to 05:00,
"22-6" = overnight, "off" = never (the worker idles).

usage: clidj_analyzer.py <clidj.db>        run forever (nice 10)
       clidj_analyzer.py --selftest
       clidj_analyzer.py --file <path>     analyze one file, print JSON
"""
import json, os, re, sqlite3, subprocess, sys, tempfile, time
import numpy as np

VERSION = 1
SR = 44100
HOP = 44
ENV_SR = SR / HOP  # must be exact: a rounded 1000 Hz skews every time by 0.23 %
WIN = 30.0
MAX_SECONDS = 3600  # ponytail: decode at most 1 h (~635 MB mono); longer mixes get first-hour values
TEMPO_SECONDS = 600  # BPM and key from the first 10 min: Essentia over a whole 1 h mix peaks at ~3.4 GB


def decode(path):
    """Mono float32 at 44.1 kHz, plus integrated loudness from the same ffmpeg pass. Goes through a temp
    file: reading a pipe into memory holds the audio twice."""
    with tempfile.TemporaryFile() as f:
        p = subprocess.run(["ffmpeg", "-nostats", "-hide_banner", "-i", path, "-t", str(MAX_SECONDS),
                            "-af", "ebur128=framelog=quiet", "-f", "f32le", "-ac", "1", "-ar", str(SR), "-"],
                           stdout=f, stderr=subprocess.PIPE)
        if p.returncode != 0:
            raise RuntimeError(p.stderr.decode(errors="replace").strip().splitlines()[-1:])
        f.seek(0)
        x = np.fromfile(f, dtype=np.float32)
    m = re.findall(r"I:\s+(-?[\d.]+) LUFS", p.stderr.decode(errors="replace"))
    lufs = float(m[-1]) if m and float(m[-1]) > -70 else None
    return x, lufs


def loud_span(x, thr=0.003, step=SR * 10):
    """First and last sample above thr (-50 dBFS), 10 s at a time: no full-length temporaries."""
    hits = [i for i in range(0, len(x), step) if (np.abs(x[i: i + step]) > thr).any()]
    if not hits:
        return None
    a, b = np.abs(x[hits[0]: hits[0] + step]) > thr, np.abs(x[hits[-1]: hits[-1] + step]) > thr
    return hits[0] + int(np.argmax(a)), hits[-1] + len(b) - 1 - int(np.argmax(b[::-1]))


def fit_grid(beats, bpm):
    """Constant grid through the tracker's beats (least squares); the tracker's own BPM is biased."""
    beats = np.asarray(beats)
    if len(beats) < 8 or bpm <= 0:
        return None
    period = 60.0 / bpm
    for _ in range(3):
        k = np.round((beats - beats[0]) / period)
        period, start = np.polyfit(k, beats, 1)
        keep = np.abs(beats - (start + k * period)) < 0.25 * period  # drop beats invented off-grid
        if keep.sum() >= 8:
            period, start = np.polyfit(k[keep], beats[keep], 1)
    return round(60.0 / period, 3)


def kick_onsets(x):
    """Rising slope of the 40-160 Hz amplitude envelope, at ENV_SR."""
    X = np.fft.rfft(x)
    f = np.fft.rfftfreq(len(x), 1 / SR)
    X[(f < 40) | (f > 160)] = 0
    full = np.zeros(len(x), dtype=complex)  # analytic signal: no 2f ripple
    full[: len(X)] = X
    full[1: len(X)] *= 2
    amp = np.abs(np.fft.ifft(full))
    amp = amp[: len(amp) // HOP * HOP].reshape(-1, HOP).mean(axis=1)
    amp = np.convolve(amp, np.ones(5) / 5, "same")
    return np.maximum(np.diff(amp, prepend=amp[0]), 0)


def anchor(x, bpm0, t0, t1):
    """Local (bpm, beat time near the window center) in [t0, t1]: grid search, then least squares
    through the matched kick onsets. Any constant detector bias cancels between two decks."""
    env = kick_onsets(x[int(t0 * SR): int(t1 * SR)])
    n = len(env)
    best = (-1.0, bpm0, 0.0, 1.0)
    for bpm in bpm0 * (1 + np.arange(-0.01, 0.0101, 0.0002)):
        period = 60 / bpm
        k = np.arange(int((n / ENV_SR) / period))
        if len(k) < 8:
            return None
        phases = np.arange(0, period, 1 / ENV_SR)
        idx = np.clip(np.round((phases[:, None] + k[None, :] * period) * ENV_SR).astype(int), 0, n - 1)
        score = env[idx].mean(axis=1)
        i = int(np.argmax(score))
        if score[i] > best[0]:
            best = (score[i], bpm, phases[i], score.mean())
    score, bpm, phase, mean = best
    period = 60 / bpm
    thr = env.mean() + 2 * env.std()
    peaks = np.flatnonzero((env[1:-1] > thr) & (env[1:-1] >= env[:-2]) & (env[1:-1] > env[2:])) + 1
    onsets = []
    for p in peaks / ENV_SR:
        if not onsets or p - onsets[-1] > 0.3 * period:
            onsets.append(p)
    onsets = np.array(onsets)
    for _ in range(3):
        if len(onsets) < 8:
            break
        k = np.round((onsets - phase) / period)
        on = np.abs(onsets - (phase + k * period)) < 0.15 * period
        if on.sum() < 8:
            break
        period, phase = np.polyfit(k[on], onsets[on], 1)
    mid = (t1 - t0) / 2
    beat = t0 + phase + round((mid - phase) / period) * period
    return {"bpm": round(float(60 / period), 4), "beat": round(float(beat), 4), "conf": round(float(score / (mean + 1e-9)), 2)}


def analyze(path, known=None):
    """known: values already in the DB (bpm, key, ...); only missing ones are computed."""
    known = known or {}
    x, lufs = decode(path)
    out = {"duration": round(len(x) / SR, 3), "lufs": lufs}
    span = loud_span(x)
    if span is None:
        return out  # silent file
    out["cue_in"], out["cue_out"] = round(span[0] / SR, 3), round(span[1] / SR, 3)
    if not known.get("bpm") or not known.get("key"):
        import essentia.standard as es  # heavy import, only when needed
        head = x[: TEMPO_SECONDS * SR]
        if not known.get("bpm"):
            bpm, beats, _, _, _ = es.RhythmExtractor2013(method="multifeature")(head)
            out["bpm"] = fit_grid(beats, bpm)
        if not known.get("key"):
            k, scale, _ = es.KeyExtractor(profileType="bgate")(head)
            out["key"] = k + ("m" if scale == "minor" else "")  # Mixxx style: F#m, Eb
    bpm = known.get("bpm") or out.get("bpm")
    if bpm:
        cin = known.get("cue_in") or out["cue_in"]
        cout = known.get("cue_out") or out["cue_out"]
        if cout - cin > 2 * WIN:
            out["intro"] = anchor(x, bpm, cin, cin + WIN)
            out["outro"] = anchor(x, bpm, cout - WIN, cout)
    return out


def analyze_isolated(path, known):
    """analyze() in a forked child: all its memory goes back to the OS after every track, and a track
    that gets the child killed (out of memory under the container's limit) fails alone instead of
    crash-looping the worker on the same file."""
    rd, wr = os.pipe()
    pid = os.fork()
    if pid == 0:
        os.close(rd)
        try:
            out = json.dumps(analyze(path, known))
        except Exception as e:
            out = json.dumps({"error": str(e) or type(e).__name__})
        with os.fdopen(wr, "w") as f:
            f.write(out)
        os._exit(0)
    os.close(wr)
    with os.fdopen(rd) as f:
        data = f.read()
    _, status = os.waitpid(pid, 0)
    if not data:
        sig = os.WTERMSIG(status) if os.WIFSIGNALED(status) else 0
        raise RuntimeError(f"analysis process died (signal {sig}); killed for using too much memory?" if sig == 9
                           else f"analysis process died (status {status})")
    r = json.loads(data)
    if "error" in r:
        raise RuntimeError(r["error"])
    return r


def save(db, tid, r):
    a, o = r.get("intro") or {}, r.get("outro") or {}
    db.execute("""UPDATE tracks SET duration = coalesce(duration, ?), lufs = coalesce(lufs, ?),
        cue_in = coalesce(cue_in, ?), cue_out = coalesce(cue_out, ?), bpm = coalesce(bpm, ?), key = coalesce(key, ?),
        intro_bpm = ?, intro_beat = ?, outro_bpm = ?, outro_beat = ?,
        analysis_src = coalesce(analysis_src, 'local'), analyzed = ? WHERE id = ?""",
               (r.get("duration"), r.get("lufs"), r.get("cue_in"), r.get("cue_out"), r.get("bpm"), r.get("key"),
                a.get("bpm"), a.get("beat"), o.get("bpm"), o.get("beat"), VERSION, tid))
    db.commit()


def in_hours(spec, hour):
    if not spec:
        return True
    if spec == "off":
        return False
    a, b = (int(v) for v in spec.split("-"))
    if not (0 <= a <= 24 and 0 <= b <= 24):
        raise ValueError(spec)
    return a <= hour < b if a <= b else hour >= a or hour < b


def run(dbpath):
    hours = os.environ.get("ANALYZE_HOURS", "").strip().lower()
    try:
        in_hours(hours, 0)
    except ValueError:
        sys.exit(f'ANALYZE_HOURS="{hours}": use start-end hours like 0-5 or 22-6, or off')
    try:
        os.nice(10)
    except (AttributeError, OSError):
        pass
    while not os.path.exists(dbpath):
        time.sleep(10)
    # SQLite would only say "unable to open database file" / "readonly database": name the fix instead.
    for p in (os.path.dirname(os.path.abspath(dbpath)), dbpath, dbpath + "-wal", dbpath + "-shm"):
        if os.path.exists(p) and not os.access(p, os.W_OK):
            st = os.stat(p)
            sys.exit(f"cannot write {p}: it belongs to {st.st_uid}:{st.st_gid}, the analyzer runs as "
                     f"{os.getuid()}:{os.getgid()}.\n  Fix: run it as the owner (Docker/Portainer stack: "
                     f"PUID={st.st_uid} PGID={st.st_gid}, same as clidj), or chown -R {os.getuid()}:{os.getgid()} "
                     f"the data folder (in Docker: the host folder mounted there)")
    db = sqlite3.connect(dbpath, timeout=30)
    db.execute("PRAGMA busy_timeout = 30000")
    import essentia.standard  # noqa: F401  load once here; every per-track child shares it (fork)
    print(f"clidj analyzer v{VERSION}: {dbpath}" + (f", hours {hours} ({time.strftime('%H:%M %Z')} now)" if hours else ""), flush=True)
    waiting = False
    while True:
        if not in_hours(hours, time.localtime().tm_hour):
            if not waiting:
                print(f"outside ANALYZE_HOURS={hours}: waiting", flush=True)
            waiting = True
            time.sleep(60)
            continue
        waiting = False
        rows = db.execute("""SELECT t.id, f.path || '/' || t.relpath, t.bpm, t.key, t.cue_in, t.cue_out FROM tracks t
            JOIN folders f ON f.id = t.folder_id WHERE t.missing = 0 AND coalesce(t.analyzed, 0) < ?
            ORDER BY t.lufs IS NOT NULL, t.id LIMIT 1""", (VERSION,)).fetchall()
        if not rows:
            time.sleep(60)
            continue
        for tid, path, bpm, key, cin, cout in rows:
            t0 = time.time()
            try:
                r = analyze_isolated(path, {"bpm": bpm, "key": key, "cue_in": cin, "cue_out": cout})
            except Exception as e:  # unreadable/corrupt file: record the attempt, keep going
                print(f"{tid} {path}: failed: {e}", flush=True)
                r = {}
            save(db, tid, r)
            left = db.execute("SELECT count(*) FROM tracks WHERE missing = 0 AND coalesce(analyzed, 0) < ?", (VERSION,)).fetchone()[0]
            print(f"{tid} {os.path.basename(path)}: {time.time() - t0:.1f}s bpm={r.get('bpm') or bpm} key={r.get('key') or key} "
                  f"lufs={r.get('lufs')} ({left} left)", flush=True)


def selftest():
    """Synthetic track: 1 s silence, 90 s of kicks at 127.7 BPM over a quiet A-minor pad, 1 s silence."""
    import tempfile, wave
    rng = np.random.default_rng(0)
    true_bpm, first, dur = 127.7, 1.0, 92.0
    t = np.arange(int(dur * SR)) / SR
    x = 0.05 * (np.sin(2 * np.pi * 220 * t) + np.sin(2 * np.pi * 261.63 * t) + np.sin(2 * np.pi * 329.63 * t))
    x += 0.01 * rng.standard_normal(len(t))
    burst = np.arange(int(0.25 * SR)) / SR
    kick = 0.8 * np.exp(-burst / 0.12) * np.sin(2 * np.pi * 60 * burst)
    beats = first + np.arange(400) * 60 / true_bpm
    for b in beats[beats < dur - 1.5]:
        i = int(round(b * SR))
        x[i: i + len(kick)] += kick
    x[: int(first * SR)] = 0
    x[int((dur - 1) * SR):] = 0
    with tempfile.TemporaryDirectory() as d:
        p = os.path.join(d, "t.wav")
        with wave.open(p, "wb") as w:
            w.setnchannels(1); w.setsampwidth(2); w.setframerate(SR)
            w.writeframes((np.clip(x, -1, 1) * 32767).astype(np.int16).tobytes())
        r = analyze(p)
    print(json.dumps(r))
    assert in_hours("", 3) and not in_hours("off", 3) and in_hours("0-5", 4) and not in_hours("0-5", 5)
    assert in_hours("22-6", 23) and in_hours("22-6", 2) and not in_hours("22-6", 12)
    near = lambda v: abs((v - first) / (60 / true_bpm) - round((v - first) / (60 / true_bpm))) * 60 / true_bpm * 1000
    assert abs(r["bpm"] - true_bpm) < 0.1, r["bpm"]
    assert abs(r["cue_in"] - first) < 0.01, r["cue_in"]
    assert r["key"] in ("Am", "C"), r["key"]
    assert r["lufs"] is not None and -30 < r["lufs"] < 0, r["lufs"]
    for w in ("intro", "outro"):
        assert abs(r[w]["bpm"] - true_bpm) < 0.05 and near(r[w]["beat"]) < 3, (w, r[w], near(r[w]["beat"]))
    print("selftest ok")


if __name__ == "__main__":
    if sys.argv[1:2] == ["--selftest"]:
        selftest()
    elif sys.argv[1:2] == ["--file"]:
        print(json.dumps(analyze(sys.argv[2])))
    else:
        run(sys.argv[1])
