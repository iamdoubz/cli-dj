# Changelog

All notable changes to clidj. Format: [Keep a Changelog](https://keepachangelog.com/en/1.1.0/);
versions follow [Semantic Versioning](https://semver.org/) (pre-1.0: anything may change).

## [Unreleased]

## [0.0.11] - 2026-12-14

### Added
- Smart playlists: `clidj playlist.smart <name> genre=house bpm=118..124 key=8A,9A notplayed=3d`.
  The tracks come from the rule each time it plays, so new and re-analyzed tracks join on their own.
  Fields: `genre` `artist` `album` `title` (contains; `a,b` = either), `bpm` `lufs` `duration` `plays`
  (number or range `lo..hi`), `key` (Camelot or note names), `notplayed` (`3d`, `12h`). Run it again to
  change the rule. Listed as `Name (smart, n)`; adding, removing or moving tracks is refused.
- Mix mode: `play.playlist|play.folder|play.library ... mix=on` orders the tracks so each one follows a
  harmonic neighbour (Camelot) at a close tempo, from a new shuffled start every lap. TUI: `M` toggles it
  for `P` and `L`. Tracks without BPM or key (not analyzed yet) land where they cost least.

## [0.0.10] - 2026-12-11

### Added
- Docker: the command socket is in the `clidj-run` volume, so another container (e.g. a website)
  can send commands. See [docs/install.md](docs/install.md#send-commands-from-another-container-eg-a-website).

## [0.0.9] - 2026-12-10

### Added
- Now-playing cover: `now-playing.jpg` (or `.png`) next to the now-playing file, named in its new
  `art` field (`""` if none). The track's embedded picture, else `cover.*` or `folder.*` in its folder.
- TUI: the current track's cover in the top right (terminals 70+ columns wide, 24-bit color).

## [0.0.8] - 2026-12-08

### Added
- README: a screenshot of the TUI.
- Docs: [use an existing Icecast server](docs/install.md#use-an-existing-icecast-server), without
  Docker or with the stack minus its Icecast.
- Analyzer schedule: `ANALYZE_HOURS` (e.g. `0-5` = midnight to 5 am, `22-6` overnight, `off` = never),
  in the `TZ` time zone (tzdata now in the image). Stack: `ANALYZER_CPUS` sets the CPU cap (default 1).
- Switch transitions without a restart: `clidj transition beatmatch|crossfade|toggle [beats=<n>]
  [crossfade=<seconds>]`, `b` in the TUI, shown in `clidj status` and the TUI header. Applies from the
  next track change and survives restarts (it overrides `beatmatch_beats`/`crossfade_seconds`, like EQ).

## [0.0.7] - 2026-12-08

### Changed
- Up next (TUI and `queue.list`) labels say where each track comes from: `[queued]` for tracks you
  added, `[library]`, `[playlist]` or `[folder]` for the rest (was `[queue]` / `[context]`).

## [0.0.6] - 2026-12-08

### Changed
- Clear startup errors when clidj or the analyzer can't write their files, instead of SQLite's
  "unable to open database file" / "attempt to write a readonly database": they name the path, its
  owner, the user they run as and the fix (`PUID`/`PGID` or `chown`). A missing `[daemon] db` folder
  is named too.
- The analyzer image's default group is 101, the same as clidj's.

## [0.0.5] - 2026-12-08

### Added
- `PUID`/`PGID` stack variables (compose `user:`), like linuxserver images: both containers run as
  that user, so a host data folder can belong to you. Default 100:101 as before.

### Fixed
- Both images work under any uid: their data, socket and Liquidsoap cache folders are writable by
  everyone in the container (no more "Permission denied" for `/.cache` or `/run/clidj`).

## [0.0.4] - 2026-12-08

### Fixed
- Analyzer memory: a 1 hour mix peaked at 3.4 GB, now about 1 GB. BPM and key come from the first
  10 minutes, decoded audio is held once, and each track is analyzed in its own short-lived process
  so memory goes back to the system after every track.

### Added
- Stream info like Mixxx's Live Broadcasting settings: `[icecast]` `description`, `url` (website),
  `genre`, `public`, and `metadata_format` for the now-playing text (`$artist`, `$title`, `$album`;
  default `$artist - $title`). Stack variables `STATION_DESCRIPTION`, `STATION_URL`, `STATION_GENRE`.
- Analyzer memory cap: `mem_limit` in the stack (`ANALYZER_MEMORY`, default 2g) and `MemoryMax=2G`
  in the systemd unit. A track that would need more is logged as failed and skipped; the analyzer
  keeps going.

## [0.0.3] - 2026-12-08

### Added
- TUI playlist editing. In playlists (`p`): Enter opens a playlist, `P` plays it, `n` creates one.
  Inside a playlist: `K`/`J` (or Shift+↑/↓) move a track, `x` removes it. In search, `+` adds the track
  to the playlist you opened last.
- `clidj playlist.move <name> <from> <to>`.
- TUI: `L` plays the whole library, shuffled. The empty "Up next" screen shows the library size and
  how to start playing, and the header shows scan progress.
- `clidj status` reports `library` (number of tracks).

### Changed
- TUI: Enter on a playlist now opens it instead of playing it (use `P`). Esc inside a playlist goes
  back to the playlists list.

## [0.0.2] - 2026-12-08

### Added
- Scan progress: `clidj status` shows the running scan (files so far, rough percentage from the
  previous scan) or the last one; `clidj scan` prints progress while it runs.
- Install guide for Linux and Windows (WSL2 / Docker Desktop): [docs/install.md](docs/install.md).
- Portainer-ready stack in `deploy/compose.yaml`: pulls the released images, config inside the stack,
  music bind-mounted from the host (`MUSIC_DIR`), variables in `deploy/stack.env.example`.

### Fixed
- Scans stopped with `database is locked (517)` when the analyzer saved a track during the scan.
- The shared data volume could be created owned by root (analyzer started first), so clidj failed
  with `unable to open database file (14)`.
- Scheduled scan errors in the log now name the folder.

## [0.0.1] - 2026-12-07

First pre-release.

### Added
- Daemon, CLI and two-deck Liquidsoap engine streaming to Icecast (mp3, aac, opus): library,
  folder and playlist playback with shuffle and repeat, queue, crossfades, loudness normalization,
  master EQ, limiter, voice-over with ducking, now-playing file.
- Library scanner for local and NAS folders, Mixxx import (BPM, key, loudness, cues, playlists,
  history), M3U import and export.
- Analyzer worker (Python + Essentia): BPM, key, loudness, silence cues and beat anchors.
- Beatmatched transitions: tempo ramp with keylock and bass swap, falling back to a crossfade
  for tracks without beat anchors.
- Terminal UI (`clidj tui`).
- Docker images built and pushed by a Gitea workflow on release: releases get `:latest`,
  pre-releases get `:dev`.

[Unreleased]: https://git.dou.bet/iamdoubz/cli-dj/compare/v0.0.11...main
[0.0.11]: https://git.dou.bet/iamdoubz/cli-dj/compare/v0.0.10...v0.0.11
[0.0.10]: https://git.dou.bet/iamdoubz/cli-dj/compare/v0.0.9...v0.0.10
[0.0.9]: https://git.dou.bet/iamdoubz/cli-dj/compare/v0.0.8...v0.0.9
[0.0.8]: https://git.dou.bet/iamdoubz/cli-dj/compare/v0.0.7...v0.0.8
[0.0.7]: https://git.dou.bet/iamdoubz/cli-dj/compare/v0.0.6...v0.0.7
[0.0.6]: https://git.dou.bet/iamdoubz/cli-dj/compare/v0.0.5...v0.0.6
[0.0.5]: https://git.dou.bet/iamdoubz/cli-dj/compare/v0.0.4...v0.0.5
[0.0.4]: https://git.dou.bet/iamdoubz/cli-dj/compare/v0.0.3...v0.0.4
[0.0.3]: https://git.dou.bet/iamdoubz/cli-dj/compare/v0.0.2...v0.0.3
[0.0.2]: https://git.dou.bet/iamdoubz/cli-dj/compare/v0.0.1...v0.0.2
[0.0.1]: https://git.dou.bet/iamdoubz/cli-dj/releases/tag/v0.0.1
