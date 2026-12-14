package main

import (
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestCamelot(t *testing.T) {
	for in, want := range map[string]int{"8A": 8, "Am": 8, "C": 20, "8b": 20, "F#m": 11, "Ebm": 2, "D#m": 2, "Bb": 18,
		"B♭m": 3, "Db": 15, "C#": 15, "E": 24, "12A": 12, "C#m": 12} {
		if got, ok := camelot(in); !ok || got != want {
			t.Errorf("camelot(%q) = %d %v, want %d", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "H", "13A", "0B", "Amaj7", "8C"} {
		if _, ok := camelot(bad); ok {
			t.Errorf("camelot(%q) accepted", bad)
		}
	}
	if c := mixCost(mixInfo{87, 8}, mixInfo{174, 8}); c != 0 {
		t.Errorf("half time costs %g", c)
	}
	for _, c := range [][3]int{{8, 9, 1}, {8, 20, 1}, {12, 1, 1}, {8, 2, 6}, {8, 21, 2}, {5, 5, 0}} {
		if got := keyDist(c[0], c[1]); got != c[2] {
			t.Errorf("keyDist(%d, %d) = %d, want %d", c[0], c[1], got, c[2])
		}
	}
}

// Smart playlist from a rule, refused edits, and mix order on top.
func TestSmartPlaylist(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.Exec(`INSERT INTO folders(id, path) VALUES (1, '/m')`)
	for _, r := range []struct {
		id    int
		genre string
		bpm   float64
		key   string
	}{{1, "Deep House", 122, "Am"}, {2, "House", 124, "F#m"}, {3, "Techno", 130, "Am"}, {4, "house", 121, "Em"},
		{5, "House", 140, "8A"}, {6, "50% House", 123, "C"}} {
		db.Exec(`INSERT INTO tracks(id, folder_id, relpath, genre, bpm, key) VALUES (?, 1, ?, ?, ?, ?)`, r.id, string(rune('a'+r.id)), r.genre, r.bpm, r.key)
	}
	db.Exec(`INSERT INTO history(track_id, started_at) VALUES (4, ?)`, time.Now().UTC().Format(time.RFC3339))
	d := &Daemon{cfg: &Config{}, db: db}
	cmd := func(c string, args []string, opts map[string]string) (any, error) {
		return commands[c](d, Req{Cmd: c, Args: args, Opts: opts})
	}
	tracks := func(c Ctx) []int64 {
		t.Helper()
		ids, err := d.ctxTracks(c)
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}

	if _, err := cmd("playlist.smart", []string{"W"}, map[string]string{"genre": "house", "bpm": "120..125", "notplayed": "1d"}); err != nil {
		t.Fatal(err)
	}
	if got := tracks(Ctx{Kind: "playlist", Name: "W"}); !slices.Equal(got, []int64{1, 2, 6}) { // 4 just played, 5 too fast
		t.Fatalf("W = %v", got)
	}
	cmd("playlist.smart", []string{"W"}, map[string]string{"key": "8A,C"}) // change the rule; Am and 8A are one key
	if got := tracks(Ctx{Kind: "playlist", Name: "W"}); !slices.Equal(got, []int64{1, 3, 5, 6}) {
		t.Fatalf("W by key = %v", got)
	}
	cmd("playlist.smart", []string{"P"}, map[string]string{"genre": "50%"}) // LIKE wildcards are literal
	if got := tracks(Ctx{Kind: "playlist", Name: "P"}); !slices.Equal(got, []int64{6}) {
		t.Fatalf("P = %v", got)
	}

	for _, bad := range []map[string]string{nil, {"bpm": "fast"}, {"key": "Q"}, {"notplayed": "3w"}, {"genre) OR 1=1 --": "x"}} {
		if _, err := cmd("playlist.smart", []string{"X"}, bad); err == nil {
			t.Errorf("rule %v accepted", bad)
		}
	}
	cmd("playlist.create", []string{"Plain"}, nil)
	if _, err := cmd("playlist.smart", []string{"Plain"}, map[string]string{"genre": "x"}); err == nil {
		t.Error("turned a normal playlist into a smart one")
	}
	if _, err := cmd("playlist.add", []string{"W", "2"}, nil); err == nil {
		t.Error("added a track to a smart playlist")
	}
	list, _ := cmd("playlist.list", nil, nil)
	if !slices.Contains(list.([]string), "W (smart, 4)") {
		t.Errorf("playlist.list = %v", list)
	}
	show, _ := cmd("playlist.show", []string{"W"}, nil)
	if s := show.([]string); s[0] != "rule: key=8A,C" || len(s) != 5 {
		t.Errorf("playlist.show = %v", s)
	}

	// Mix: every track once, and each step from 8A goes to a Camelot neighbour at a close tempo.
	for seed := range uint64(20) {
		got := tracks(Ctx{Kind: "library", Mix: true, Seed: seed})
		if s := slices.Sorted(slices.Values(got)); !slices.Equal(s, []int64{1, 2, 3, 4, 5, 6}) {
			t.Fatalf("mix lost tracks: %v", got)
		}
		// 1 = Am 122: Em 121 (4) and C 123 (6) are the best next tracks while either is left
		if rest := got[slices.Index(got, 1)+1:]; (slices.Contains(rest, 4) || slices.Contains(rest, 6)) && rest[0] != 4 && rest[0] != 6 {
			t.Fatalf("seed %d: after 1 came %d: %v", seed, rest[0], got)
		}
	}
}
