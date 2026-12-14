// clidj: a headless streaming DJ. `clidj daemon` runs the service; any other command is sent to it.
// Copyright (C) 2026 iamdoubz. Licensed under the GNU AGPL v3 or later.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"slices"
	"strings"
	"time"
)

var version = "dev" // set at build time: -ldflags "-X main.version=v0.0.1"

const usage = `usage: clidj [--config file] [--socket path] <command> [args] [key=value ...]

  daemon                          run the service (reads --config)
  tui                             interactive terminal UI
  version
  status | skip | history [since=2026-12-01]
  next.set <id>                   play this track next ("change the song")
  queue.add <id>... | queue.remove <pos> | queue.clear | queue.list
  play.playlist <name> | play.folder <dir> | play.library    [shuffle=on] [mix=on]
                                  mix=on orders by key and tempo (Camelot neighbours, close BPM)
  repeat off|one|all
  playlist.list | playlist.show <name> | playlist.create <name> | playlist.delete <name>
  playlist.add <name> <id>... | playlist.remove <name> <pos> | playlist.move <name> <from> <to>
  playlist.smart <name> <field=value>...   rule-based playlist, kept up to date; fields:
      genre= artist= album= title=  contains (a,b = either)   key=8A,9A,Am   notplayed=3d|12h
      bpm= lufs= duration= plays=   number or range: 118..124, -16.., ..3
  playlist.import-m3u <name> <file> | playlist.export-m3u <name> <file>
  library.search <words> | scan [folder]
  import.mixxx <mixxxdb.sqlite> [map=/mixxx/prefix=/clidj/prefix]
  eq.set low=<dB> mid=<dB> high=<dB> | voice.duck <0..1>
  transition [beatmatch|crossfade|toggle] [beats=<n>] [crossfade=<seconds>]
  stream.start | stream.stop
  analyze.status | analyze.redo <id>... | all      (analysis runs in the clidj-analyzer worker)
`

func main() {
	log.SetFlags(0)
	cfgPath := flag.String("config", env("CLIDJ_CONFIG", "/etc/clidj/clidj.toml"), "config file (daemon)")
	sock := flag.String("socket", env("CLIDJ_SOCKET", "/run/clidj/clidj.sock"), "daemon socket")
	flag.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	flag.Parse()
	args := flag.Args()
	switch {
	case len(args) == 0 || args[0] == "help":
		flag.Usage()
	case args[0] == "version":
		fmt.Println(version)
	case args[0] == "tui":
		if err := runTUI(*sock); err != nil {
			log.Fatal(err)
		}
	case args[0] == "daemon":
		log.SetFlags(log.LstdFlags)
		cfg, err := loadConfig(*cfgPath)
		if err != nil {
			log.Fatal(err)
		}
		if flagSet("socket") {
			cfg.Daemon.Socket = *sock
		}
		log.Fatal(runDaemon(cfg))
	default:
		os.Exit(client(*sock, args))
	}
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func flagSet(name string) (set bool) {
	flag.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return
}

func runDaemon(cfg *Config) error {
	if err := checkWritable(cfg); err != nil {
		return err
	}
	db, err := openDB(cfg.Daemon.DB)
	if err != nil {
		return err
	}
	d := &Daemon{cfg: cfg, db: db}
	var eq, duck, tr string // runtime changes survive restarts
	d.getState("eq", &eq)
	fmt.Sscanf(eq, "%g %g %g", &cfg.EQ.Low, &cfg.EQ.Mid, &cfg.EQ.High)
	d.getState("duck", &duck)
	fmt.Sscanf(duck, "%g", &cfg.Voice.Duck)
	d.getState("transition", &tr)
	fmt.Sscanf(tr, "%t %d %g", &cfg.Playback.BeatmatchOn, &cfg.Playback.Beatmatch, &cfg.Playback.Crossfade)
	d.loadPlayer()
	for _, f := range cfg.Folders { // register folders now so the library is usable before the first scan
		db.Exec(`INSERT OR IGNORE INTO folders(path) VALUES (?)`, strings.TrimSuffix(f.Path, "/"))
	}
	d.scanSchedule()
	go d.superviseEngine()
	log.Printf("clidj daemon: socket %s", cfg.Daemon.Socket)
	return d.serve(cfg.Daemon.Socket)
}

// checkWritable fails at startup, with the fix spelled out, when clidj can't write its own files.
// Otherwise SQLite only says "unable to open database file" or "attempt to write a readonly database".
func checkWritable(cfg *Config) error {
	db := cfg.Daemon.DB
	for key, p := range map[string]string{"db": db, "now_playing_file": cfg.Daemon.NowPlaying, "socket": cfg.Daemon.Socket} {
		if err := os.MkdirAll(dirOf(p), 0o755); err != nil {
			return fmt.Errorf("cannot create folder %s for [daemon] %s = %q (%v): point it at a folder clidj can write, e.g. /data/...",
				dirOf(p), key, p, err)
		}
	}
	for _, p := range []string{dirOf(db), db, db + "-wal", db + "-shm", dirOf(db) + "/engine.liq", dirOf(cfg.Daemon.NowPlaying), dirOf(cfg.Daemon.Socket)} {
		fi, err := os.Stat(p)
		if err != nil {
			continue // a file not made yet: its folder is checked
		}
		if fi.IsDir() {
			f, err := os.CreateTemp(p, ".clidj-write-test-*")
			if err == nil {
				f.Close()
				os.Remove(f.Name())
				continue
			}
		} else if f, err := os.OpenFile(p, os.O_WRONLY, 0); err == nil {
			f.Close()
			continue
		}
		msg := fmt.Sprintf("cannot write %s, clidj runs as %d:%d", p, os.Getuid(), os.Getgid())
		if uid, gid, ok := owner(fi); ok {
			msg = fmt.Sprintf("cannot write %s: it belongs to %d:%d, clidj runs as %d:%d.\n"+
				"  Fix: run clidj as the owner (Docker/Portainer stack: PUID=%d PGID=%d, for the analyzer too),\n"+
				"  or give the files to clidj: chown -R %d:%d %s (in Docker: the host folder mounted there)",
				p, uid, gid, os.Getuid(), os.Getgid(), uid, gid, os.Getuid(), os.Getgid(), dirOf(db))
		}
		return errors.New(msg)
	}
	return nil
}

func dirOf(p string) string { return p[:max(0, strings.LastIndexAny(p, `/\`))] }

// call sends one command to the daemon and returns its data.
func call(sock string, r Req) (json.RawMessage, error) {
	c, err := net.DialTimeout("unix", sock, 3*time.Second)
	if err != nil {
		return nil, fmt.Errorf("daemon not reachable at %s: %v", sock, err)
	}
	defer c.Close()
	if slices.Contains([]string{"scan", "import.mixxx"}, r.Cmd) {
		c.SetDeadline(time.Now().Add(6 * time.Hour)) // a first scan of a big NAS library takes a while
	} else {
		c.SetDeadline(time.Now().Add(30 * time.Second))
	}
	json.NewEncoder(c).Encode(r)
	sc := bufio.NewScanner(c)
	sc.Buffer(nil, 64<<20)
	if !sc.Scan() {
		return nil, fmt.Errorf("no answer from daemon")
	}
	var resp Resp
	var data json.RawMessage
	resp.Data = &data
	json.Unmarshal(sc.Bytes(), &resp)
	if !resp.OK {
		return nil, fmt.Errorf("%s", resp.Error)
	}
	return data, nil
}

// client sends one command and prints the result: strings and lists plainly, anything else as JSON.
func client(sock string, args []string) int {
	r := Req{Cmd: args[0], Opts: map[string]string{}}
	for _, a := range args[1:] {
		if k, v, ok := strings.Cut(a, "="); ok && !strings.ContainsAny(k, `/\ `) && k != "" {
			r.Opts[k] = v
		} else {
			r.Args = append(r.Args, a)
		}
	}
	if r.Cmd == "scan" {
		defer showScanProgress(sock)()
	}
	data, err := call(sock, r)
	if err != nil {
		fmt.Fprintln(os.Stderr, "clidj:", err)
		return 1
	}
	var s string
	var list []string
	switch {
	case json.Unmarshal(data, &s) == nil:
		fmt.Println(s)
	case json.Unmarshal(data, &list) == nil:
		fmt.Println(strings.Join(list, "\n"))
	default:
		fmt.Println(string(data))
	}
	return 0
}

// showScanProgress prints the daemon's scan progress to stderr until the returned stop is called:
// one updating line on a terminal, a line every 10 s otherwise (docker exec without -t, logs).
func showScanProgress(sock string) (stop func()) {
	fi, _ := os.Stderr.Stat()
	tty := fi != nil && fi.Mode()&os.ModeCharDevice != 0
	every := 10 * time.Second
	if tty {
		every = time.Second
	}
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		t := time.NewTicker(every)
		defer t.Stop()
		shown := false
		for {
			select {
			case <-done:
				if shown && tty {
					fmt.Fprint(os.Stderr, "[K")
				}
				return
			case <-t.C:
			}
			data, err := call(sock, Req{Cmd: "status"})
			var s struct{ Scan string }
			if err != nil || json.Unmarshal(data, &s) != nil || !strings.HasPrefix(s.Scan, "scanning") {
				continue
			}
			if tty {
				fmt.Fprint(os.Stderr, "[K", s.Scan)
			} else {
				fmt.Fprintln(os.Stderr, s.Scan)
			}
			shown = true
		}
	}()
	return func() { close(done); <-finished }
}
