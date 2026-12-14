# cli-dj: Plan

A headless daemon that streams to Icecast, controlled through a CLI and a TUI.
It is **not** a music player, a Mixxx replacement, or a tag editor. Music folders are read-only, and everything the app learns about a track lives in its own database.

Name: **clidj**.

Phase 0 results: [spikes/README.md](spikes/README.md).

---

## 1. Decisions so far

| Topic | Decision |
|---|---|
| Audio engine | **Liquidsoap 2.4.x** handles decoding, transitions, DSP, encoding and output |
| Control plane | **Go**: one static binary, mostly idle, uses few resources (see §11) |
| Platforms | Ubuntu (systemd) and Docker |
| Interfaces | One daemon, controlled by a CLI and a TUI over a local Unix socket. HTTP POST comes later, on the same command layer (§4) |
| Output | Icecast only. Several mounts, each its own format and bitrate (MP3, AAC, Opus). Shoutcast later |
| Local audio out | None. Stream only |
| Input formats | mp3, wav, flac, aac/m4a, opus (decoded by Liquidsoap through ffmpeg) |
| Database | SQLite (WAL mode). Sized for 1M tracks |
| License | AGPL-3.0. Liquidsoap (GPL) runs as a separate process; the analysis tools are GPL/AGPL. All compatible |

---

## 2. Architecture

```
            ┌──────────── clidj daemon (Go) ─────────────┐
 clidj CLI ─┤  command layer (one dispatcher)            │
 clidj TUI ─┤   ├─ unix socket transport  (now)          │
 [HTTP]   ─ ┤   └─ http transport         (later)        │
            │  library: scanner · Mixxx import · SQLite  │
            │  queue: playlists · repeat · shuffle       │
            │  planner: picks next track + transition    │
            │  analyzer worker (background, nice'd)      │
            │  writers: now-playing.json · history       │
            └──────┬──────────────────────▲──────────────┘
   generates .liq, │ supervises process,  │ "next?" (process.read)
   sends commands  │ (liquidsoap socket)  │ "track started" (on_track)
            ┌──────▼──────────────────────┴──────────────┐
            │ Liquidsoap                                 │
            │ deck A ─┐ (queue → soundtouch → gain)      │
            │ deck B ─┴→ add → master EQ → voice → limit │
            │  → fallback → N × output.icecast           │
            └──────────────┬─────────────────────────────┘
       input.harbor /live ─┘ (your mic, via any Icecast source client)
```

**The daemon is the single source of truth.** Liquidsoap stays thin. Every time it needs a track it asks the daemon "what's next?", so queue, shuffle and repeat logic live only in Go.

Liquidsoap pulls tracks from the daemon:
- About 20 s before a transition, the deck engine calls `process.read("clidj next")`. That is one short process every few minutes, which is fine.
- The daemon returns the next track plus its transition plan (BPMs, phase anchors, target beat, gain). The engine pushes the track onto the idle deck. 20 s of real time is plenty for any file to be prepared; if the deck still isn't ready when the gate should open, the engine does a plain crossfade.
- `on_track` runs `clidj event track-started <id>`. That updates the now-playing file and history.

The daemon pushes commands to Liquidsoap over its Unix socket (`settings.server.socket`): skip, EQ changes, voice level.

---

## 3. Audio chain (Liquidsoap, generated from config)

```
deck A: request.queue → switch(gate) → soundtouch(tempo={getter}) → amplify({track gain × fade})
deck B: same                                                         # roles swap every transition
 → add(normalize=false, [A, B])      # the deck engine runs crossfades and beatmatches (section 8)
 → master EQ: 3 bands (LR4 crossovers at 250 Hz / 4 kHz), amplify({getter}) per band, add
 → smooth_add(normal=music, special=input.harbor, p=duck_level)   # voice-over
 → clip(limit(threshold=-1.))        # limit is a 50 ms-attack compressor; clip is the hard ceiling
 → fallback([music, <configured fallback>])
 → output.icecast × N  (%mp3 / %fdkaac / %opus, fallible=true, on_error = backoff)
```

Why not `cross()` and ffmpeg filters (Phase 0 findings):
- Time-stretchers can't live inside `cross()` (clock unification error).
- ffmpeg filter graphs around `input.harbor` can't share a clock.

The native operators shown above can, and their gains are getters, so they change at runtime for free.

Each format and bitrate is encoded once. Icecast counts every mount as a source, so raise `<sources>` in icecast.xml when using more than 2 mounts.

---

## 4. Command layer (built so HTTP is easy to add later)

Every action is a named command with JSON args and a JSON result. Transports only translate:

- Unix socket: newline-delimited JSON, `{"cmd":"queue.add","args":{"track":123}}` → `{"ok":true,"data":...}`, plus a `subscribe` command that streams events to the TUI.
- Later HTTP: `POST /cmd/queue.add` with the same body. Adding it is one small file; the commands themselves don't change.

Initial commands:

```
status | skip | next.set <track>          # "change the song"
queue.add|remove|clear|list
play.playlist <name> | play.folder <dir> | play.library   [--shuffle]
repeat off|one|all
playlist.create|delete|add|remove|list|import-m3u|export-m3u
library.search <q> | scan [folder] | analyze [--missing]
import.mixxx <db> --map 'D:\Music=/mnt/nas/music'
eq.set master low=+1 mid=0 high=-1
voice.duck <0..1>
stream.start|stop | history [--since]
```

The CLI is a thin client over these commands. In Docker you run `docker exec clidj clidj status`, or mount the socket directory onto the host.

---

## 5. Data model (SQLite)

```sql
folders(id, path, scan_mode, scan_interval)        -- watch|interval|manual|startup
tracks(id, folder_id, relpath, size, mtime, missing,
       title, artist, album, genre, duration,
       bpm, intro_phase, outro_phase, key, lufs, peak, cue_in, cue_out,  -- phases: local beat anchors (section 12)
       analysis_src,                               -- 'mixxx' | 'local' | null
       UNIQUE(folder_id, relpath))
tracks_fts  -- FTS5 over title/artist/album, for search
playlists(id, name)
playlist_tracks(playlist_id, pos, track_id)
history(id, track_id, started_at, ended_at, skipped)
state(key, value)                                  -- queue, repeat mode, shuffle order
```

Analysis results are plain columns on `tracks`. There are no separate analysis tables because nothing needs them yet.

---

## 6. Library at scale (20k today, built for 1M)

- **Incremental scan.** Walk the folder and compare `(size, mtime)` against the DB. Only new or changed files get their tags read. Writes are batched in transactions of 1000 rows. A rescan of an unchanged 1M-file NAS library costs mostly `stat` calls.
- **NAS safety (protects your data).** If a folder root is missing, unreadable, or suddenly returns 0 files, abort the scan. Never mark the whole library missing because a mount dropped.
- **Scan modes are set per folder:** `startup`, `interval`, `manual`, `watch`.
  - Note: inotify does **not** see changes another machine makes on NFS or SMB. Use `interval` for NAS folders and keep `watch` for local disks only.
- **Shuffle.** Keep a permutation of int32 track IDs in memory (≈4 MB at 1M tracks) and persist the cursor. No `ORDER BY random()`. Every track plays once before any repeats.
- **Search** uses FTS5. Nothing ever loads the whole library into memory except the ID permutation.
- **Tags** are read with a pure-Go reader. If duration is missing at queue time, run a single `ffprobe` on that one track.

---

## 7. Mixxx import (one-time, then optional re-sync)

Read `mixxxdb.sqlite` (read-only). Verified against your DB (schema 39) in Phase 0; see [spikes/README.md](spikes/README.md#04-mixxx-import).

- `library` + `track_locations`: path, bpm, key, replaygain (→ LUFS = −18 − 20·log10(rg)), duration
- `beats` blob (`BeatGrid-2.0` protobuf): BPM. Its phase is only a starting point (section 12).
- `cues` type 8 (N60dB sound) → cue_in/cue_out; types 6/7 (intro/outro) kept for later transition modes
- `Playlists`: `hidden=0` → playlists, `hidden=1` → Auto DJ queue (optional), `hidden=2` → play history (26 sessions, 58k plays)
- **Path mapping** is required: `/home/dwdoubet/Music/Shares/NasPlex/` → wherever clidj mounts `\\192.168.1.40\Plex\Music`. Imported tracks are matched to scanned tracks by the mapped path.

---

## 8. Transitions

All transitions run on the **two-deck engine**, so plain crossfades and beatmatches share one code path. A crossfade is simply a beatmatch with both rates fixed at 1.0. Build the engine in Phase 1, not Phase 3, so we never have two transition systems.

### 8.1 Default: skip silence + fixed crossfade (MVP)
- `cue_in`/`cue_out` = first and last audible points. They come from Mixxx's N60dB cue or from clidj's analysis.
- `cue_out` trims the outgoing track (end-of-file trimming is accurate in every format).
- The incoming track is **never seeked**, because `cue_in` seeks are off by 100–190 ms on lossy formats. It plays its leading silence muted, and the fade-in starts at `cue_in`.
- The fade length is `crossfade_seconds` (configurable).

### 8.2 Beatmatch ramp (your 138 → 142 example)
Given current track A (bpmA) and next track B (bpmB):

1. Normalize half and double time: try `bpmB`, `2·bpmB` and `bpmB/2`, and keep the closest. If `|bpmB/bpmA − 1| > max_bpm_diff` (default 4%), do a plain crossfade (§8.1).
2. Transition length is **N beats** (default 32), not seconds: `L = N · 60/bpmA`.
3. Tempo ramps linearly over L: `T(t) = bpmA + (bpmB − bpmA)·t/L`.
   - A plays at rate `T(t)/bpmA`: it starts at 1.0 and speeds up to 142/138.
   - B plays at rate `T(t)/bpmB`: it starts at 138/142 and settles at exactly 1.0 when A is gone.
4. **Phase:** A's transition starts exactly on one of A's beats (`outro_phase + k·60/bpmA`, picked so the transition ends near `cue_out`). B reaches its target beat at that same instant (see "How the engine hits the beat" below). Both are on a beat at the same tempo, so they stay locked.
5. **Plan one track ahead:** when the daemon hands Liquidsoap track A, it has already chosen B and puts the plan in A's metadata (`clidj_next_id`, `clidj_ramp_*`). If the queue changes after that, the transition function sees the mismatch and does a plain crossfade instead.
6. **Bass swap:** during the transition, cut A's lows and bring in B's. This uses the same ffmpeg shelf filters with gain values that change over time.

**Keylock (original pitch is kept): `soundtouch`, verified in Phase 0.** Over 4 BPM scenarios (speed-up and slow-down, 126–174 BPM) × 5 formats, in real time, the worst beat phase error was **3.5 ms** and pitch drift **≤ 0.01 %**. `ffmpeg.filter.rubberband` isn't in the official image, and it isn't needed. `stretch` (pitch follows tempo) stays as `keylock = "off"`.

How the engine hits the beat (each step answers a Phase 0 finding, see [spikes/README.md](spikes/README.md#02-beatmatch--keylock)):
1. Push B onto the idle deck early. B waits behind a `switch` gate, because push→play latency is non-deterministic.
2. Compute `ts`, the main-clock time A reaches its planned beat, from A's exact elapsed time.
3. Open B's gate on frame `n`, early enough to pre-roll B from its file start (never seek) to its target beat. Set B's pre-roll rate so it covers exactly `target_beat` seconds of B in the time until `ts`. That absorbs the sub-frame remainder.
4. B stays muted until `ts`, then the ramp and fade start. The one-frame switch delay is compensated by opening one frame early (`latency = frame duration`).
5. B's target beat is a beat at least 0.5 s in, to leave room for the pre-roll. Later: pick a phrase boundary (8/16/32 beats).

The engine is exact. The limiting factor is the **beat-grid data** (section 12): on real music the grids are often 25–50 ms off unless refined locally. Also open for Phase 3: the CPU cost of two always-on soundtouch instances.

### 8.3 Future transition modes
Mixxx-style intro/outro using imported cues; smart shuffle that orders a queued playlist by BPM and key (Camelot) for better transitions.

---

## 9. Voice-over ("chime in")

- `input.harbor` listens on a mount (e.g. `/live`, password from config). From any machine you connect an Icecast source client to it, for example BUTT on a laptop or a phone app.
- **Point the client at clidj's harbor port (8005), never at Icecast.** Icecast can't mix two sources: a second client on the stream's mount is rejected or replaces the music. That's why earlier attempts with BUTT and a phone app couldn't "go over" the stream. Mixing has to happen upstream, in Liquidsoap. Verified in Phase 0 with an Icecast-protocol source client.
- BUTT: type Icecast, address = clidj host, port 8005, mountpoint `live`, user `source`, password from `[voice]`. Monitor your mic directly, not the stream: listeners hear you a few seconds late.
- Talking from outside the LAN means exposing port 8005; prefer a VPN (WireGuard/Tailscale) over opening it to the internet.
- While you're connected, `smooth_add` fades the music down to `duck_level` (e.g. 0.25), and brings it back when you disconnect.
- Voice is mixed in **after** the master EQ and **before** the limiter, so it's never clipped and isn't EQ'd like the music.
- Optional later: a mic gain and a light compressor on the voice path.

---

## 10. Streaming behavior

- **Icecast location:** defaults to `localhost` (same machine). `host`/`port` in config point it at a remote server when needed. Icecast's own `<bind-address>` decides whether other machines can reach it.
- **Outputs:** a list in config; each entry has mount, format (`mp3|aac|opus`), bitrate, name and genre. Encoders are Liquidsoap's native `%mp3`, `%fdkaac` and `%opus`; fdk-aac is included in the official image. Verified in Phase 0.
- **Reconnect:** `output.icecast` `on_error(~restart_in)` → retry after 2, 4, 8, 16, 32 s (5 attempts), then `restart_in(null)` stops retrying. The counter resets in `on_connect` (`on_start` does not fire on reconnect). The daemon reports `stream: down`, and `clidj stream.start` restarts it. Verified in Phase 0.
- **Fallback when the queue is empty** (config `fallback = ...`):
  - `playlist:<name>`: loop a playlist
  - `track:<path>`: loop a single track
  - `stop`: the output is fallible, so the stream ends cleanly
- **Now-playing file:** written atomically (temp file + rename) on every track start. The track-start hook sits on the deck mix, because track marks don't survive `smooth_add`:
  ```json
  {"title":"…","artist":"…","album":"…","duration":312.4,"started_at":"2026-12-07T20:15:03Z"}
  ```
  `started_at` is the only extra field: it lets consumers compute the current position.
- **Icecast metadata:** set from the same data (`artist - title`).
- **History:** one row per track start, with `ended_at` and `skipped` filled in on the next track change.

---

## 11. Resource budget

- The Go daemon mostly sleeps: it wakes for socket commands, "next?" calls and scans. Expect around 10–20 MB RSS.
- Liquidsoap does the real work. **Measured in Phase 0** (3 encoders, EQ, limiter, voice input; Docker Desktop): **≈ 93 MB RAM, ~12 % of one CPU core.** Icecast: ≈ 3 MB. The two soundtouch decks add to this; measure in Phase 1.
- The analyzer runs one worker at a time by default, under `nice` and `ionice`. Full analysis takes ~5.6 s per track (measured on your library). The Mixxx import covers BPM, key, loudness and cues for 75 % of your library; the phase anchors (section 12) only need the first and last minute of each track.
- Go vs. Rust: since Go isn't in the audio path, Rust would save a few MB and cost a lot of development time. Stay with Go.

---

## 12. Analysis (BPM, beat offset, key, loudness, silence)

Runs as one external tool, a Python + Essentia container (pip wheels) that decodes with ffmpeg (the same decoder Liquidsoap uses), so no cgo. Results of the Phase 0 bake-off on 150 of your tracks ([details](spikes/README.md#bake-off-on-your-library)):

| Value | Source |
|---|---|
| BPM | Mixxx when imported; else a least-squares constant-grid fit through Essentia's beats. Raw Essentia BPM was off by up to 1.7 BPM; the fit gets within 0.06 BPM on synthetic tracks |
| Key | Mixxx when imported; else Essentia `bgate` profile (best of 3: 65 % identical to Mixxx, 73 % counting relative major/minor) |
| Loudness | Mixxx ReplayGain (→ LUFS) when imported; else Essentia EBU R128. They agree within 0.2 LU |
| cue_in / cue_out | Mixxx N60dB cue when imported; else first/last audible sample |
| **Beat phase** | **Two local anchors per track, `intro_phase` and `outro_phase`**, fitted on kick-drum onsets in the first and last ~60 s of music. Computed for **every** track, including Mixxx imports |

Why local phase anchors: measured against the audio's own onsets, a single constant grid is often 25–50 ms off at one end. Only 39 of 150 Mixxx grids were within 20 ms at both intro and outro, and Essentia's raw grids were worse. Mixxx snaps BPM to a round value when close (half your grids are whole numbers), so its grids drift. Beatmatch only needs A's outro and B's intro to be right. **Validation: render real-track transitions and listen.**

Loudness target: configurable, default **−14 LUFS**. That's the level most streaming platforms use, so the stream won't sound quiet next to other stations. Every track is normalized to this target, and the limiter (ceiling −1 dBFS) catches any peaks that would go over.

---

## 13. Config (single TOML file)

```toml
[daemon]
socket = "/run/clidj/clidj.sock"
db     = "/var/lib/clidj/clidj.db"
now_playing_file = "/var/lib/clidj/now-playing.json"

[[folders]]
path = "/mnt/nas/music"
scan = "interval"          # watch | interval | manual | startup
interval = "6h"

[playback]
fallback = "playlist:station-ids"   # playlist:<name> | track:<path> | stop
crossfade_seconds = 6
loudness_target = -14.0    # LUFS

[beatmatch]
enabled = true
max_bpm_diff = 0.04
beats = 32
keylock = "soundtouch"     # soundtouch | off (= stretch: pitch follows tempo)

[eq]
low = 0.0
mid = 0.0
high = 0.0                 # dB, master
limiter_ceiling = -1.0     # dBFS

[voice]
enabled = true
mount = "/live"
port = 8005
password = "…"
duck_level = 0.25

[icecast]
host = "localhost"         # same machine by default; any host/IP for a remote Icecast
port = 8000
password = "…"
retries = 5

[[outputs]]
mount = "/stream.mp3"
format = "mp3"
bitrate = 192

[[outputs]]
mount = "/stream.aac"
format = "aac"
bitrate = 128

[[outputs]]
mount = "/stream.opus"
format = "opus"
bitrate = 96
```

The daemon generates the `.liq` script from this file. Users never edit Liquidsoap code.

---

## 14. Deployment

- **Docker:** a single image based on the official `savonet/liquidsoap:v2.4.x`, plus the static `clidj` binary. Mount music **read-only** (`/mnt/nas/music:/music:ro`); Docker then guarantees the no-writes rule. Config and DB go in a `/data` volume, and the socket in a `/run/clidj` volume.
- **Ubuntu:** a systemd unit for `clidj`. It starts and supervises Liquidsoap as a child process and restarts it if it crashes. Ubuntu's apt Liquidsoap usually lags behind, so install the release `.deb` from the Liquidsoap GitHub page and pin the version.
- Releases: goreleaser builds the binary and the Docker image.

---

## 15. Phases

**Phase 0: spikes (go/no-go)**. See [spikes/README.md](spikes/README.md).
1. ✅ Pipeline: 3 encoders, Icecast, EQ, limiter, voice-over, reconnect. ≈ 93 MB, ~12 % CPU.
2. ✅ Beatmatch + keylock engine: two decks, ≤ 3.5 ms phase error, ≤ 0.01 % pitch drift (synthetic tracks).
3. ✅ Analysis bake-off on 150 of your tracks: loudness and key settled; beat phase needs local anchors.
4. ✅ Mixxx DB: every field decoded, path mapping verified, 7,188 beat grids.
5. ⏳ Local phase anchors + real-track transitions rendered for a listening test.

**Phase 1: MVP (replaces Mixxx for your daily stream)**. Built; see [README.md](README.md). Verified end to end in Docker with Icecast: crossfades without gaps, skip, queue and `next.set` (re-picks a track the engine already fetched), repeat and shuffle, playlists and M3U, EQ and duck, history, now-playing, reconnect backoff, the stream ending when nothing is left and coming back when something is queued, and resuming an interrupted track after a restart. Daemon plus Liquidsoap: **≈ 72 MB RAM, ~13 % of one core** (two decks, 3 encoders). Deviations from the plan:
- Fallback is decided in Go (the daemon hands out fallback tracks), not by a Liquidsoap `fallback`.
- The engine stops the outputs itself after 3 s with nothing to play, because `smooth_add` keeps the mix alive with silence.
- Tracks without loudness data (not in Mixxx, not yet analyzed) play at 0 dB until the Phase 2 analyzer covers them.
- `stream.stop` disconnects from Icecast; the engine keeps playing (and logging history) meanwhile.
- Each transition stalls the Liquidsoap clock by 0.2–0.3 s when the next file opens. No audio is lost (it catches up, and Icecast buffers), but it was measured on a Docker Desktop bind mount; re-measure on Linux with the NAS.
- Config, SQLite, scanner (startup/interval/manual), Mixxx import with path mapping
- Queue, playlists (M3U), repeat one/all/off, shuffle (playlist/folder/library)
- Command layer + CLI, `.liq` generation + Liquidsoap supervision
- Two-deck engine (section 8) with skip silence + crossfade, loudness normalization, limiter, master EQ
- Voice-over (harbor + ducking): proven in Phase 0, and it costs almost nothing to include
- Multi-format outputs, reconnect with backoff, fallback modes
- Now-playing JSON, history
- Docker image + systemd unit

**Phase 2: local analyzer worker.** Built: [analyzer/clidj_analyzer.py](analyzer/clidj_analyzer.py), a separate worker (container or systemd unit) that writes into clidj.db and fills only empty values, so Mixxx imports stay intact (they get just the beat anchors). Loudness comes from ffmpeg's EBU R128 filter in the same decode pass: within ±0.03 LU of Mixxx on 30 of your tracks. Priority: tracks without loudness first. `analyze.status`, `analyze.redo <id>|all`. Anchors are stored as `intro_bpm/intro_beat`, `outro_bpm/outro_beat`. Not done: analyzing upcoming queue tracks first (the worker doesn't know the queue).

**Phase 3: beatmatch.** Built in [engine.liq](engine.liq): when both tracks have beat anchors and their tempos (half/double time normalized) are within `max_bpm_diff`, the transition is an N-beat (`beatmatch_beats`, default 32) tempo ramp with keylock (soundtouch per deck) and a bass swap at the midpoint; otherwise the 8.1 crossfade. Tested in real time through Icecast with click tracks on known grids (A left, B right, C left; 138→142→139 bpm): **worst beat phase error 2.5 ms on both transitions**, pitch steady to 0.03 %, tempo settles exactly on the incoming track's bpm. CPU: no measurable difference with beatmatch on. Changes from 8.2, each forced by a measurement:
- **Beat source: local anchors only** (`intro_*`/`outro_*`, analyzer). The DB has no Mixxx grid offset, so Mixxx-only tracks crossfade until the analyzer has anchored them. If the listening test favors Mixxx grids, that's a new column plus an import change.
- **Planned in the engine, not the daemon**, from both plans; **committed ~5 s before B's gate opens** (not when the track is handed over), so `next.set`/queue changes still apply until then. Fetch lead grew to 20 s + 0.75 s/beat.
- **soundtouch never resets between tracks** (Liquidsoap's operator has no flush, and puts the next track's mark before the stretcher's leftover). A reused deck therefore started the next track 6–60 ms late, varying. Fix: `load()` parks the deck on `blank()` for a frame through `source.dynamic`, so soundtouch sleeps and wakes up with a new, empty SoundTouch. `started` only counts a track mark once the deck's input has begun the track (the parking inserts marks of its own).
- **Pre-roll is closed loop**: every frame, B's rate = (target beat − B's position) / (time to ts), from B's measured position (output-side elapsed + Σ(rate−1)·frame). That absorbs gate latency and request timing; the log reports how far off B landed ("next track 0 ms off its beat").
- **Bass swap** with Liquidsoap's native `filter(mode="high", 250 Hz)` per deck, wetness 0→1 around the ramp's midpoint, instead of ffmpeg shelves (ffmpeg filter graphs break the clock here). Volume: B fades in over the first half, A out over the second.
- **Skip**: during B's muted pre-roll it cancels the beatmatch and crossfades now; during a ramp or crossfade the engine answers `busy` (before, a skip during a crossfade carried over and skipped the incoming track too).
- Found on the way: soundtouch/`source.dynamic` report an infinite duration, so durations (status, cue_out fallback for unanalyzed tracks) now come from the deck's queue.

**Phase 4: TUI.** Built: `clidj tui` ([tui.go](tui.go), Bubble Tea v2). Now playing with progress, up next (enter = play next, x = remove), search (enter = play next, a = add to queue), playlists (S = shuffle), 7-day history, live EQ (←→ band, ↑↓ dB), repeat, on/off air, voice duck. It polls `status` and `queue.list` once a second instead of a `subscribe` event stream: simpler, and cheap on a local socket. Tested with a model test and in a real pseudo-terminal against the Docker stack. Found and fixed on the way: Liquidsoap reports a not-yet-known duration as `inf`, which made the daemon's JSON reply fail silently.

**Smart playlists and mix mode.** Built ([smart.go](smart.go)): `playlist.smart` stores a rule (JSON in `playlists.rule`) that becomes parameterized SQL each time the playlist plays; `mix=on` on any `play.*` shuffles, then chains greedily by Camelot distance and tempo (half/double time counts as close) in windows of 200 tracks, so it stays fast on a whole library. Not done: tuning the key/tempo weights by ear, phrase-aware ordering by energy.

**Backlog:** HTTP POST transport, Shoutcast, record stream to file, `watch` scan mode, Mixxx intro/outro transitions.

---

## 16. Open questions

Decided: −14 LUFS loudness target; keylock during beatmatch (soundtouch); name `clidj`; Icecast on the same machine by default, configurable for remote.

1. Voice-over client: do you already have one you like (BUTT, a phone app), or should the TUI offer a "go live" helper later?
2. Listening test: once phase anchors exist, I'll render a handful of real beatmatched transitions from your library for you to judge by ear.
