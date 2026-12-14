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
  More than one folder: see [Several music folders](#several-music-folders).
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

## Several music folders

clidj takes any number of `[[folders]]`, e.g. a NAS share and a local disk. All of them make one
library: search, `play.library`, smart playlists and mix mode see every folder; `play.folder <dir>`
plays one. Each folder has its own scan schedule.

```toml
[[folders]]
path = "/music"          # NAS
scan = "interval"
interval = "6h"

[[folders]]
path = "/music-local"    # local disk: cheap to rescan
scan = "interval"
interval = "1h"
```

Don't put one folder inside another (e.g. `/music` and `/music/local`): their tracks would overlap.

**Linux (systemd):** add the block with the folder's real path to `/etc/clidj/clidj.toml`, then
`sudo systemctl restart clidj`. The service can already read the whole filesystem. The analyzer finds
the new tracks in the database by itself.

**Docker / Portainer:** a folder must be mounted into the containers before clidj can see it. In
[deploy/compose.yaml](../deploy/compose.yaml), add the mount to **both** `clidj` and `analyzer`, at the
same container path (the analyzer opens files by the path clidj stored), and the block above to the
config at the bottom of the file:

```yaml
    volumes:
      - ${MUSIC_DIR:-/mnt/Plex}:/music:ro
      - /path/on/host/music:/music-local:ro   # in clidj AND analyzer
```

Then update the stack. clidj registers new folders at startup and scans them on schedule; to scan one
now: `clidj scan /music-local` (Docker: `docker exec <stack>-clidj-1 clidj scan /music-local`). The folder
must be on the Docker host: music on another computer has to be shared and mounted on the host first,
like the NAS.

## Send commands from another container (e.g. a website)

The Docker stack puts clidj's command socket in the `clidj-run` volume. Any container on the same
Docker host can mount it and send the same commands as the CLI, one JSON line each:
`{"cmd":"skip"}`, `{"cmd":"next.set","args":["1234"]}`. The answer is one JSON line too:
`{"ok":true,"data":"ok"}` (`skip` answers `"busy"` while a transition is under way).

```yaml
services:
  web:
    volumes:
      - clidj-run:/run/clidj
volumes:
  clidj-run:
    external: true
```

The socket is read/write for clidj's group (`PGID`, default 101) only. The web server's user must be
in that group. PHP-FPM and Apache workers only get the groups listed for their user in `/etc/group`
(compose's `group_add` doesn't reach them), so add it in the web image:

```dockerfile
RUN groupadd -g 101 clidj && usermod -aG clidj www-data   # Alpine: addgroup -g 101 clidj && addgroup www-data clidj
```

PHP:

```php
function clidj(string $cmd, array $args = []): array {
    $s = @stream_socket_client('unix:///run/clidj/clidj.sock', $errno, $err, 3);
    if (!$s) return ['ok' => false, 'error' => "clidj not reachable: $err"];
    stream_set_timeout($s, 30);
    fwrite($s, json_encode(['cmd' => $cmd, 'args' => $args]) . "\n");
    $line = fgets($s);
    fclose($s);
    return $line ? json_decode($line, true) : ['ok' => false, 'error' => 'no answer'];
}
```

Anyone who can reach the page that calls it controls the stream: check who is asking (e.g. local
network only) in the endpoint itself, not just by hiding the button.

## Use an existing Icecast server

clidj is an Icecast source client, like Mixxx or BUTT: it streams to any Icecast you already run,
on the same machine or elsewhere. Install clidj as above (Linux or Docker) and skip Icecast.

**Config** (`/etc/clidj/clidj.toml`, or the stack's config section in Docker):

```toml
[icecast]
host = "localhost"                 # or the server's address
port = 8000
user = "source"
password = "<the server's source-password>"
name = "My Station"

[[outputs]]
mount = "clidj.mp3"                # a mount name nothing else uses on that server
format = "mp3"
bitrate = 192
```

**Check on the server:**

1. **Mount names.** Each `[[outputs]]` mount must be free. If Mixxx or another source already streams
   to `/stream.mp3`, Icecast refuses the second one: pick other names or stop the other source.
2. **Source limit.** Every output is one source. A stock `icecast.xml` allows two
   (`<limits><sources>2</sources>`), fewer than clidj's three default outputs: raise it, or keep
   only the outputs you need.
3. **Credentials.** `password` is the server's `<source-password>`. If the mounts have their own
   `<mount><username>`/`<password>`, use those; clidj uses one user and password for all its outputs.
4. **Remote server.** `host` is its address; the clidj machine must reach that port (firewall).
5. **Server restarts.** clidj retries 2, 4, 8 ... s and gives up after `retries` (default 5, about a
   minute). Then `clidj stream.start` (or `t` in the TUI) connects again. Raise `retries` if the
   server is often down for longer.

**Docker / Portainer with an existing Icecast:** in [deploy/compose.yaml](../deploy/compose.yaml)

- delete the `icecast:` service and the `depends_on: [icecast]` line under `clidj`
  (`ICECAST_ADMIN_PASSWORD` and `ICECAST_PORT` are then unused);
- in the config section, set `host` and `port` to the server, `password` to its source password
  (`ICECAST_SOURCE_PASSWORD`), and the mounts as above;
- if Icecast runs on the Docker host itself, use `host = "host.docker.internal"` and add to the
  `clidj` service:

  ```yaml
      extra_hosts: ["host.docker.internal:host-gateway"]
  ```

  Icecast must then listen on an address containers can reach (`<bind-address>` 0.0.0.0, or none),
  not only 127.0.0.1.
