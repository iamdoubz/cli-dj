# Compile and install

clidj has three parts:

| Part | What it is | Needs |
|---|---|---|
| `clidj` | Daemon, CLI and TUI, one static Go binary | Go 1.26+ to build, nothing to run |
| Liquidsoap 2.4.7 | Audio engine, started and supervised by the daemon | Its own package |
| Analyzer | `analyzer/clidj_analyzer.py`: BPM, key, loudness, beat anchors | Python 3.10–3.14, ffmpeg, Essentia (x86_64 only) |

The daemon and the analyzer share one SQLite file. Docker or Portainer users don't need any of
this: see [deploy/compose.yaml](../deploy/compose.yaml).

## Build

```sh
git clone https://git.dou.bet/iamdoubz/cli-dj.git && cd cli-dj
go build -trimpath -ldflags "-s -w -X main.version=$(git describe --tags --always)" -o clidj .
./clidj version
```

No C compiler needed (pure-Go SQLite). Go 1.21 or newer downloads the 1.26 toolchain by itself.

Cross-compile for Linux from any machine, e.g. from Windows PowerShell:

```powershell
$env:GOOS = "linux"; $env:GOARCH = "amd64"   # or arm64
go build -trimpath -ldflags "-s -w" -o clidj .
Remove-Item Env:GOOS, Env:GOARCH
```

## Linux (Ubuntu 24.04 / Debian 13)

**1. Liquidsoap 2.4.7.** Download the `.deb` for your release and CPU from
[the 2.4.7 release](https://github.com/savonet/liquidsoap/releases/tag/v2.4.7)
(e.g. `liquidsoap_2.4.7-ubuntu-noble-ocaml4.14.2-3_amd64.deb`), then:

```sh
sudo apt install ./liquidsoap_2.4.7-*.deb
liquidsoap --version
```

**2. clidj and its user.**

```sh
sudo install -m 755 clidj /usr/local/bin/
sudo useradd -r -d /var/lib/clidj -s /usr/sbin/nologin clidj
sudo install -d /etc/clidj && sudo cp clidj.example.toml /etc/clidj/clidj.toml
```

Edit `/etc/clidj/clidj.toml`:

- `[daemon]`: `db = "/var/lib/clidj/clidj.db"`, `now_playing_file = "/var/lib/clidj/now-playing.json"`
  (keep `socket = "/run/clidj/clidj.sock"`).
- `[[folders]]`: `path` = your music folder (e.g. a NAS mount such as `/mnt/Plex`), `scan = "interval"` for NAS shares.
- `[icecast]`: host, port, source password. `[voice]`: password.

**3. Service.**

```sh
sudo cp deploy/clidj.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now clidj
journalctl -u clidj -f            # look for "scan /music: N files ..."
```

The service sees the whole filesystem read-only except `/var/lib/clidj` and `/run/clidj`, so your music
can't be written to. If the music is a network mount, make sure it mounts at boot (fstab with `_netdev`).

**4. Analyzer** (x86_64: Essentia has no ARM wheels; on a Raspberry Pi, skip it and import from Mixxx instead).

```sh
sudo apt install ffmpeg python3-venv
sudo python3 -m venv /opt/clidj-analyzer
sudo /opt/clidj-analyzer/bin/pip install essentia numpy
sudo cp analyzer/clidj_analyzer.py /opt/clidj-analyzer/
sudo cp deploy/clidj-analyzer.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now clidj-analyzer
```

**5. Use it.** The socket belongs to the `clidj` group:

```sh
sudo usermod -aG clidj $USER      # log out and back in once
clidj status
clidj play.library shuffle=on
clidj tui
```

**Update:** rebuild, `sudo install -m 755 clidj /usr/local/bin/ && sudo systemctl restart clidj`. For the
analyzer, copy the new `clidj_analyzer.py` and restart `clidj-analyzer`.

## Windows

clidj does not run natively on Windows: the daemon drives Liquidsoap through Unix sockets and POSIX
shell commands, and Essentia has no Windows build. Two ways that work:

**WSL2** (closest to a normal install):

```powershell
wsl --install -d Ubuntu-24.04
```

Then open Ubuntu and follow the Linux steps above. Windows drives appear under `/mnt/c/...`; a NAS share
mounts as on any Linux (`sudo apt install cifs-utils`, then an fstab entry). Turn on systemd in WSL if
`systemctl` says it isn't running: add `[boot]` / `systemd=true` to `/etc/wsl.conf`, then
`wsl --shutdown`. To reach the stream from other machines, see Microsoft's WSL networking docs
(mirrored networking mode) or port-forward 8000.

**Docker Desktop**: run [deploy/compose.yaml](../deploy/compose.yaml) as is, and use the CLI with
`docker exec -it <stack>-clidj-1 clidj tui`.

`go build` on Windows produces a `clidj.exe`, but it's only useful for development (tests, the TUI
against a test daemon). To deploy, cross-compile for Linux as above.
