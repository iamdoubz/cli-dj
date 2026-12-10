package main

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A library of 3 tracks: queue before context, repeat off/all/one, fallback, resume after restart.
func TestPlayerOrder(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.Exec(`INSERT INTO folders(id, path) VALUES (1, '/m')`)
	for i, n := range []string{"a.mp3", "b.mp3", "c.mp3"} {
		db.Exec(`INSERT INTO tracks(id, folder_id, relpath) VALUES (?, 1, ?)`, i+1, n)
	}
	db.Exec(`INSERT INTO playlists(id, name) VALUES (1, 'fb')`)
	db.Exec(`INSERT INTO playlist_tracks VALUES (1, 1, 3)`)
	d := &Daemon{cfg: &Config{}, db: db}
	d.cfg.Playback.Fallback = "stop"
	d.p.Repeat = "off"
	play := func() int64 { id := d.peek(); d.advance(id); return id }
	want := func(got []int64, exp ...int64) {
		t.Helper()
		for i := range exp {
			if got[i] != exp[i] {
				t.Fatalf("got %v, want %v", got, exp)
			}
		}
	}

	d.p.Ctx = Ctx{Kind: "library"}
	d.p.ids, _ = d.ctxTracks(d.p.Ctx)
	d.p.Queue = []int64{3}
	want([]int64{play(), play(), play(), play(), d.peek()}, 3, 1, 2, 3, 0) // queue first, then context, then stop

	d.p.Repeat = "all"
	want([]int64{play(), play(), play(), play()}, 1, 2, 3, 1) // wraps

	d.p.Repeat = "one"
	want([]int64{play(), play()}, 1, 1)

	d.p.Repeat, d.p.Ctx, d.p.ids = "off", Ctx{}, nil
	d.cfg.Playback.Fallback = "playlist:fb"
	want([]int64{play(), play()}, 3, 3) // fallback playlist loops

	d.p.Current = 2 // interrupted by a restart: plays again first
	d.resume()
	want([]int64{play(), d.p.Current}, 2, 2)

	d.p.Ctx = Ctx{Kind: "library", Shuffle: true, Seed: 42}
	d.p.ids, _ = d.ctxTracks(d.p.Ctx)
	seen := map[int64]bool{}
	for range 3 {
		seen[play()] = true
	}
	if len(seen) != 3 {
		t.Fatalf("shuffle must play every track once per lap, got %v", seen)
	}

	// Up next labels: your queue, then where the rest comes from.
	d.p.Ctx = Ctx{Kind: "playlist", Name: "fb"}
	d.p.ids, d.p.Ctx.Pos, d.p.Queue = []int64{3}, 0, []int64{1}
	got, _ := d.cmdQueueList(Req{})
	if l := got.([]string); len(l) != 2 || !strings.HasPrefix(l[0], "1. [queued] 1:") || !strings.HasPrefix(l[1], "2. [playlist] 3:") {
		t.Fatalf("queue.list: %q", l)
	}
}

// transition: switches what the engine is told, keeps the beatmatch length, persists, rejects bad values.
func TestTransition(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := &Daemon{cfg: &Config{}, db: db}
	d.cfg.Daemon.Socket = filepath.Join(dir, "clidj.sock")
	d.cfg.Playback.BeatmatchOn, d.cfg.Playback.Beatmatch, d.cfg.Playback.Crossfade = true, 32, 6
	l, err := net.Listen("unix", d.liqSock())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	got := make(chan string, 10)
	go func() { // fake engine: record the command, answer ok
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(c).ReadString('\n')
			got <- strings.TrimSpace(line)
			fmt.Fprint(c, "ok\nEND\n")
			c.Close()
		}
	}()
	step := func(r Req, wantLiq, wantSay string) {
		t.Helper()
		out, err := d.cmdTransition(r)
		if err != nil {
			t.Fatal(err)
		}
		if s := <-got; s != wantLiq {
			t.Fatalf("engine got %q, want %q", s, wantLiq)
		}
		if !strings.HasPrefix(out.(string), wantSay) {
			t.Fatalf("said %q, want %q...", out, wantSay)
		}
	}
	step(Req{Args: []string{"toggle"}}, "clidj.transition 0 6", "crossfade 6 s")
	step(Req{Args: []string{"toggle"}}, "clidj.transition 32 6", "beatmatch 32 beats")
	step(Req{Args: []string{"crossfade"}, Opts: map[string]string{"crossfade": "8"}}, "clidj.transition 0 8", "crossfade 8 s")
	step(Req{Args: []string{"beatmatch"}, Opts: map[string]string{"beats": "16"}}, "clidj.transition 16 8", "beatmatch 16 beats")
	var st string
	d.getState("transition", &st)
	if st != "true 16 8" {
		t.Fatalf("saved %q", st)
	}
	for _, r := range []Req{{Opts: map[string]string{"beats": "0"}}, {Opts: map[string]string{"crossfade": "-1"}}, {Args: []string{"bogus"}}} {
		if _, err := d.cmdTransition(r); err == nil {
			t.Fatalf("%v: no error", r)
		}
	}
	if out, _ := d.cmdTransition(Req{}); out != "beatmatch 16 beats (crossfade 8 s when it can't)" || len(got) != 0 {
		t.Fatalf("query: %q, sent %d", out, len(got))
	}
}

// Cover: embedded picture first, else Folder.JPG; written as now-playing.jpg/.png, the other removed.
func TestCoverArt(t *testing.T) {
	dir := t.TempDir()
	body := append([]byte("\x00image/png\x00\x03\x00"), "\x89PNG-embedded"...)
	frame := append([]byte{'A', 'P', 'I', 'C', 0, 0, 0, byte(len(body)), 0, 0}, body...)
	hdr := []byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, byte(len(frame))}
	os.WriteFile(filepath.Join(dir, "a.mp3"), append(append(hdr, frame...), make([]byte, 64)...), 0o644)
	os.WriteFile(filepath.Join(dir, "b.mp3"), make([]byte, 64), 0o644)
	if got := string(coverArt(filepath.Join(dir, "b.mp3"))); got != "" {
		t.Fatalf("no art: %q", got)
	}
	os.WriteFile(filepath.Join(dir, "Folder.JPG"), []byte("jpeg-folder"), 0o644)
	if got := string(coverArt(filepath.Join(dir, "a.mp3"))); got != "\x89PNG-embedded" {
		t.Fatalf("embedded: %q", got)
	}
	if got := string(coverArt(filepath.Join(dir, "b.mp3"))); got != "jpeg-folder" {
		t.Fatalf("folder fallback: %q", got)
	}

	np := filepath.Join(dir, "now-playing.json")
	exists := func(n string) bool { _, err := os.Stat(filepath.Join(dir, n)); return err == nil }
	if writeArt(np, []byte("\x89PNG...")) != "now-playing.png" || !exists("now-playing.png") {
		t.Fatal("png not written")
	}
	if writeArt(np, []byte("jpeg")) != "now-playing.jpg" || !exists("now-playing.jpg") || exists("now-playing.png") {
		t.Fatal("jpg not written or png left behind")
	}
	if writeArt(np, nil) != "" || exists("now-playing.jpg") {
		t.Fatal("no art: jpg left behind")
	}
}
