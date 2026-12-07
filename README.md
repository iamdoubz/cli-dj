# clidj

A headless DJ for internet radio: it plays your library to Icecast with crossfades, loudness
normalization, a master EQ, a limiter and voice-over, controlled from the command line.
Not a music player, not a Mixxx replacement, never writes to your music. See [PLAN.md](PLAN.md).

Status: **Phase 1 (MVP)**. Beatmatching (Phase 3) and the TUI (Phase 4) come later.

## Run

- Docker: `docker build -t clidj .`, then [deploy/compose.yaml](deploy/compose.yaml).
- Ubuntu: [deploy/clidj.service](deploy/clidj.service).

Config: [clidj.example.toml](clidj.example.toml). The daemon generates and supervises the
Liquidsoap script from it.

## Use

```
clidj scan                                   # first scan of the folders in the config
clidj import.mixxx mixxxdb.sqlite map=/home/me/Music/=/music/   # BPM, key, loudness, cues, playlists, history
clidj play.playlist Pop shuffle=on
clidj library.search daft punk              # -> ids
clidj next.set 1234                          # play this next
clidj skip | status | history | repeat all
clidj eq.set low=-2 | voice.duck 0.3 | stream.stop
```

`clidj help` lists every command. The now-playing file (`now_playing_file`) holds
`{"title","artist","album","duration","started_at"}` for the current track, `{}` when idle.

**Voice-over:** point BUTT or a phone app at clidj's port 8005 (mount `live`, user `source`,
password from `[voice]`), not at Icecast. The music ducks while you talk.

## License

AGPL-3.0-or-later.
