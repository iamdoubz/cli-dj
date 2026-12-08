package main

import (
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
