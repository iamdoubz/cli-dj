<p align="center">
  <img src="docs/imgs/cli-dj-banner.svg" alt="A radio turntable spinning with eq bands bouncing up and down to the rhythm of the beat">
</p>

# clidj

A headless DJ for internet radio: it plays your library to Icecast with beatmatched or crossfaded
transitions (tempo ramp with keylock, needs the analyzer's beat anchors), loudness
normalization, a master EQ, a limiter and voice-over, controlled from the command line.
Not a music player, not a Mixxx replacement, never writes to your music. See [PLAN.md](PLAN.md).

Status: **Phases 1–4** (MVP, analyzer, beatmatch, TUI).

## Run

- Docker / Portainer: [deploy/compose.yaml](deploy/compose.yaml) (Icecast + clidj + analyzer, pulls the
  released images, music bind-mounted from the host, config inside the stack). Set the variables from
  [deploy/stack.env.example](deploy/stack.env.example) as the stack's environment variables.
- Linux (and Windows via WSL2): [docs/install.md](docs/install.md), build from source and install as systemd services.

Guides live in [docs/](docs/).

The **analyzer** ([analyzer/](analyzer/)) is a separate worker (Python + Essentia + ffmpeg) that fills in
BPM, key, loudness, silence cues and beat anchors for every track that lacks them, writing into
clidj's database. It never overwrites values imported from Mixxx. Progress: `clidj analyze.status`.
To keep it to quiet hours set `ANALYZE_HOURS=0-5` (with `TZ`), `off` to pause it; `ANALYZER_CPUS` caps its CPU.

Config: [clidj.example.toml](clidj.example.toml). The daemon generates and supervises the
Liquidsoap script from it.

## Use

`clidj tui` opens the terminal UI: now playing, up next, L = play the whole library, search (enter = play next, a = queue),
playlists (open, play, create, + adds from search, K/J reorder, x remove; M mix on/off), history, live EQ, b beatmatch/crossfade, on/off air, voice duck. Quitting it doesn't stop the stream.

![clidj tui](docs/imgs/tui.png)

```
clidj scan                                   # first scan of the folders in the config
clidj import.mixxx mixxxdb.sqlite map=/home/me/Music/=/music/   # BPM, key, loudness, cues, playlists, history
clidj play.playlist Pop shuffle=on
clidj playlist.smart Warmup genre=house bpm=118..124 notplayed=3d   # rule-based, stays current
clidj play.playlist Warmup mix=on            # mix: harmonic neighbours (Camelot) at close tempos
clidj library.search daft punk              # -> ids
clidj next.set 1234                          # play this next
clidj skip | status | history | repeat all
clidj eq.set low=-2 | voice.duck 0.3 | stream.stop
clidj transition crossfade | beatmatch | toggle   # also beats=16 crossfade=8; from the next track change
```

`clidj help` lists every command. The now-playing file (`now_playing_file`) holds
`{"title","artist","album","duration","started_at","art"}` for the current track, `{}` when idle.
`art` names the cover written next to it (`now-playing.jpg` or `.png`; `""` if none): the track's
embedded picture, else `cover.*` or `folder.*` (jpg/png) in its folder. Add `?` + `started_at` to
its URL so browsers don't show a cached cover.

**Voice-over:** point BUTT or a phone app at clidj's port 8005 (mount `live`, user `source`,
password from `[voice]`), not at Icecast. The music ducks while you talk.

## License

AGPL-3.0-or-later.

## Releases

What changed in each version: [CHANGELOG.md](CHANGELOG.md). Move the Unreleased entries under the new
version when you tag a release.

Publishing a release in Gitea runs [.gitea/workflows/docker.yaml](.gitea/workflows/docker.yaml), which builds
`clidj` and `clidj-analyzer` and pushes them to this Gitea's container registry, e.g.
`git.dou.bet/iamdoubz/clidj`:

- release `v0.0.1` → `:0.0.1` and `:latest`
- pre-release → `:<version>` and `:dev`

One-time setup: a repository secret `REGISTRY_TOKEN` holding a personal access token with package
write access, and a runner that has the docker CLI and a docker socket. `clidj version` prints the
release tag the binary was built from.
