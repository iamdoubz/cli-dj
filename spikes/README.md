# Phase 0 spikes

Throwaway prototypes that answer "will this work?" before Phase 1. All of them run against
`savonet/liquidsoap:v2.4.7` in Docker. Results below were measured on 2026-12-07.

| Spike | Status |
|---|---|
| 01 pipeline (Icecast, 3 encoders, EQ, limiter, voice-over, reconnect) | **Pass** |
| 02 beatmatch with keylock | **Pass**: two-deck design, not `cross()` |
| 03 analysis bake-off (150 of your tracks) | **Done.** Loudness and key are fine; **beat grids from either source aren't accurate enough for beatmatching**, so a local phase-refinement step is needed |
| 04 Mixxx DB import | **Pass**: every field decoded, path mapping verified |

---

## 02: beatmatch + keylock

Synthetic tracks with exact beat grids (A in the left channel, B in the right) are mixed by
Liquidsoap. `analyze.py` then measures the phase between A's and B's clicks, the tempo before
and after the ramp, and pitch.

```sh
python gen.py <dir> 138 142 0.5 0.3   # bpm_a bpm_b first_beat_a first_beat_b
python plan.py <dir> 16               # 16-beat transition
SYNC=auto EXT=mp3 sh run.sh <dir> soundtouch 0.04 0.04
python analyze.py <dir>/out_decks_soundtouch.wav
sh matrix.sh <scratch>                # 4 scenarios x 5 formats, real time (~7 min)
```

**Result (real time, 4 BPM scenarios × wav/flac/mp3/m4a/opus = 20 runs): worst beat phase error
1.7–3.5 ms, pitch drift ≤ 0.01 %.** Scenarios: 138→142, 142→138, 126→130.5, 174→172. After the
ramp the incoming track runs at exactly its native BPM (interval jitter 0.01 ms).

What we learned (each one changed the design):

1. **`soundtouch`/`stretch` cannot be used inside `cross()`.** Liquidsoap fails with "Clock
   unification error": a time-stretcher needs its own clock. → **Two-deck engine:** two
   `request.queue`s, each followed by its own `soundtouch` and `amplify`, mixed with `add()`.
   The script runs the transition itself instead of `cross()`.
2. **Push → play latency of `request.queue` is non-deterministic** (it varied by ±120 ms between
   runs). → Deck B sits behind a `switch` gate that opens on an exact main-clock frame.
3. **`cue_in` seeks are inaccurate on lossy files** (mp3 +112 ms, aac +156 ms, opus −190 ms; wav
   and flac are exact). → The incoming track is **never seeked**. It plays from the file start,
   muted (pre-roll), at a rate chosen so it reaches its target beat exactly at transition start.
   That rate also absorbs the sub-frame remainder (the gate can only open on a frame boundary)
   and warms soundtouch up, which removes the smeared first beat.
4. **The remaining offset is exactly one frame** (the switch takes effect one frame after the
   gate opens). It's structural, so `latency = frame duration` (0.04 s by default).
5. **Offline rendering (`sync="none"`) lies about request readiness.** Requests are prepared on
   a background thread in wall-clock time while the clock races ahead, so slow-to-probe files
   (m4a) weren't ready at gate time. In real time (production) B is pushed ~20 s ahead and
   this doesn't happen. The engine still needs a rule: **if deck B isn't ready when the gate
   should open, do a plain crossfade.**
6. Keylock with `soundtouch` (included in the official image) is clean: 0.00–0.01 % pitch
   drift. `ffmpeg.filter.rubberband` is **not** in the official image, so the plan's three-way
   bake-off is down to soundtouch. It works, so we use it.

Still open (Phase 3): CPU cost of two always-on soundtouch instances, and choosing the target
beat on a phrase boundary (8/16/32 beats).

## 01: streaming pipeline

`compose.yaml` runs Icecast 2.5 + Liquidsoap. `next.sh` stands in for `clidj next`, and
`gen-tracks.sh` makes one 45 s test track per format, each with 2 s of silence at both ends.

```sh
sh gen-tracks.sh <tracks_dir>
TRACKS=<tracks_dir> docker compose -p clidj-spike up -d
```

| Check | Result |
|---|---|
| 3 mounts (mp3 192k, AAC 128k via `%fdkaac`, opus 96k) with now-playing metadata | ✅ |
| Format cycling mp3→flac→m4a→opus→wav, skip-silence via `liq_cue_in/out`, 4 s crossfade | ✅ no silent gaps in a 2 min recording |
| Voice-over: Icecast source client → `input.harbor` :8005/live, `smooth_add` ducking | ✅ music RMS 0.150 → 0.055 while talking, recovers after |
| Master 3-band EQ changed at runtime over the Unix socket (`eq 12 0 0`) | ✅ low band +12 dB / −30 dB audible in the stream ~2 s later |
| Limiter + clip with +12 dB bass boost | ✅ peak capped at 0.93 (≈ −0.6 dBFS) |
| Reconnect backoff 2/4/8/16/32 s, then give up; counter resets on reconnect | ✅ (after fixing: use `on_connect`, not `on_start`) |
| Now-playing JSON | ✅ (hook must be on the music source: `smooth_add` drops track marks) |
| **Resources** (3 encoders + EQ + limiter + harbor) | **Liquidsoap ≈ 93 MB RAM, ~12 % of one core. Icecast ≈ 3 MB** |

What we learned:

- **ffmpeg filter graphs around `input.harbor` fail** ("Cannot unify two nested clocks"). The EQ
  uses native operators instead: Linkwitz-Riley crossovers (two 2nd-order Butterworth stages per
  edge) at 250 Hz / 4 kHz, with an `amplify` getter per band and an `add` to sum them. Because
  the gains are getters, they can change at runtime and per transition (bass swap) at no extra cost.
- `limit()` is a compressor (50 ms attack), so `clip()` after it is the real ceiling.
- Liquidsoap's `on_connect` callback takes no arguments; `on_error` gets `~restart_in`.
- `fdk-aac` is built into the official image.

## 03: analysis

`Dockerfile` builds Essentia (pip wheels) + aubio + ffmpeg. `analyze.py` decodes with ffmpeg
(the same decoder Liquidsoap uses; Essentia's bundled one rejected some codecs) and prints one
JSON line per file: BPM, beat-grid offset, key (edma / bgate / krumhansl profiles), EBU R128
loudness, cue in/out.

```sh
docker build -t clidj-analysis-spike spikes/03-analysis
docker run --rm -v /music:/m:ro clidj-analysis-spike /m/track.mp3 ...
```

On the synthetic tracks:
- Essentia's raw BPM was off by up to 1.7 BPM (172.27 for a 174 track). **A least-squares
  constant-grid fit through its detected beats brings every track within 0.06 BPM.**
- Beat-grid offset error is −17 ± 12 ms (a consistent early bias, which largely cancels between
  two tracks).
- Speed: ~0.9 s per 40 s of audio, i.e. ~5 s for a 4 min track on one core. 20k tracks would take
  ~28 h, which is why importing from Mixxx matters.

### Bake-off on your library

`bakeoff.py sample` picks 150 random analyzed tracks (50 each of flac, mp3 and m4a) and copies them
from the NAS (read-only). `bakeoff.py compare` compares them against Mixxx. `judge.py` measures
each beat grid against onsets detected in the audio itself, in the first and last 60 s of music.

| Measure | Result |
|---|---|
| Loudness: Essentia EBU R128 vs Mixxx ReplayGain 2.0 (`L = −18 − 20·log10(rg)`) | median −0.1 LU, p10–p90 within 0.2 LU: **agree** |
| BPM within 1 % of Mixxx | 104/150; 7 more at half/double/3:2 |
| Key, Essentia `bgate` profile (best of 3) vs Mixxx | 97/150 identical, 110/150 counting relative major/minor |
| cue_in vs Mixxx N60dB cue | median +3 ms |
| Analysis time | 5.6 s median per track (one core) |
| **Beat grid within 20 ms of the audio's onsets, intro / outro** | **Mixxx 64 / 66 of 150, clidj 44 / 62 of 150**; Mixxx within 20 ms at *both* ends: 39/150 |

The judge reads −15 ms on a perfect grid (measured on synthetic tracks); the numbers above
correct for it. On real music the judge is a rough instrument: spectral flux also fires on
hi-hats and snares. But the conclusion holds either way: **a single constant grid per track,
whether Mixxx's or ours, is often 25–50 ms off at one end.** Mixxx snaps BPM to a round value when
it's close (`rounding=V4`; 4,255 of your 8,723 grids are whole numbers), so a 127.9 BPM track
gets a 128 BPM grid that drifts ~0.1 s over 3 minutes, and tempo drifts in live-played music.

**Decision:** clidj stores BPM plus **two local phase anchors**, `intro_phase` and `outro_phase`.
Each is fitted on that region's kick-drum onsets, for every track, including Mixxx imports. That
costs only the two windows' worth of analysis. Beatmatch uses A's `outro_phase` and B's
`intro_phase`. Next: implement it and **render real-track transitions for a listening test**,
which is the only trustworthy judge.

### Phase anchors (`anchors.py`)

For each region (first/last 30 s of music), the script searches local BPM (±1 %) and phase on a
kick-band (40–160 Hz) onset envelope, then least-squares fits the grid through the matched
kick onsets. `python anchors.py --selftest`: on synthetic kicks at 127.7 BPM, searched from
128, it lands within 0.001 BPM and 0.5 ms. It runs in **0.7 s per track**. Any constant bias
of the kick detector cancels in a transition, because both decks use the same detector.

On your 150 tracks, anchors and Mixxx's grid agree (±0.05 beat) in ~30 % of windows. There's a
second peak at exactly half a beat (an off-beat lock by one of them, possibly offbeat bass in
the kick band) and a broad floor. A third detector (spectral flux, `judge.py`) isn't a referee:
it locks onto hi-hats. So `02-beatmatch/real.py` renders 8 real pairs where the two disagree,
each on both grids, under blind X/Y labels, for a listening test. **Result: pending.**

## 04: Mixxx import

`read_mixxx.py <db>` reads the DB read-only and decodes the beat-grid protobufs with a
~30-line reader (no dependencies).

Your library (Mixxx schema 39): 11,695 tracks (2,506 missing on disk); 7,188 present tracks have
`BeatGrid-2.0` grids from qm-tempotracker, and all decode and match `library.bpm`. Watch out: a
first beat before 0 is stored as a sign-extended 64-bit varint. Imported data:

- **Paths:** `/home/dwdoubet/Music/Shares/NasPlex/` → `\\192.168.1.40\Plex\Music\` (60/60 sampled
  files found). 241 tracks live in a local `~/Music/Plex/` folder that isn't on the NAS.
- **Cues** (positions in samples, i.e. frames × channels): type 6 intro, 7 outro, 8 = N60dB sound
  (first and last audible point; that is clidj's cue_in/cue_out). 8,721 tracks have all three.
- **ReplayGain** ratio → LUFS (matches Essentia, see above). **Key** text (`F#m`, `Eb`).
- **Playlists:** `hidden=0` regular (4), `hidden=1` Auto DJ queue, `hidden=2` history sessions
  (26 sessions, 58k plays, 2025-02 → 2026-10) → seed clidj's history. Crates are empty.
