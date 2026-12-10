package main

import (
	"image"
	"image/color"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// Playlist editing end to end: real daemon on a socket, driven by TUI key presses.
func TestTUIPlaylistEdit(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.Exec(`INSERT INTO folders(id, path) VALUES (1, '/m')`)
	for i, n := range []string{"Alpha", "Bravo", "Charlie"} {
		db.Exec(`INSERT INTO tracks(id, folder_id, relpath, artist, title) VALUES (?, 1, ?, 'Band', ?)`, i+1, n+".mp3", n)
	}
	d := &Daemon{cfg: &Config{}, db: db}
	sock := filepath.Join(dir, "s")
	go d.serve(sock)
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	m := &tui{sock: sock, mode: "main", w: 120, h: 30}
	var run func(tea.Cmd)
	run = func(c tea.Cmd) { // run a command and feed its message back; Batch/Sequence children in order, no ticks
		if c == nil {
			return
		}
		msg := c()
		if v := reflect.ValueOf(msg); v.Kind() == reflect.Slice {
			for i := range v.Len() {
				run(v.Index(i).Interface().(tea.Cmd))
			}
			return
		}
		if _, ok := msg.(dataMsg); !ok { // status polls need the engine; skip
			m.Update(msg)
		}
	}
	press := func(keys ...any) {
		for _, k := range keys {
			msg := tea.KeyPressMsg{Code: tea.KeyEnter}
			switch k := k.(type) {
			case rune:
				msg = tea.KeyPressMsg{Code: k, Text: string(k)}
			case string:
				for _, r := range k {
					_, c := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
					run(c)
				}
				continue
			case tea.KeyPressMsg:
				msg = k
			}
			_, c := m.Update(msg)
			run(c)
		}
	}
	enter, esc := tea.KeyPressMsg{Code: tea.KeyEnter}, tea.KeyPressMsg{Code: tea.KeyEscape}
	order := func() string {
		rows, _ := db.Query(`SELECT t.title FROM playlist_tracks pt JOIN tracks t ON t.id = pt.track_id WHERE pt.playlist_id =
			(SELECT id FROM playlists WHERE name = 'Mix') ORDER BY pt.pos`)
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			rows.Scan(&s)
			out = append(out, s)
		}
		return strings.Join(out, ",")
	}

	press('p', 'n', "Mix", enter) // new playlist
	if len(m.list) != 1 || m.list[0] != "Mix (0)" {
		t.Fatalf("playlists after create: %q (flash %q)", m.list, m.flash)
	}
	press(enter, '/', "band", enter, '+', 'j', '+', 'j', '+', esc) // open it, then add all three from search
	if got := order(); got != "Alpha,Bravo,Charlie" {
		t.Fatalf("after adding: %s (flash %q)", got, m.flash)
	}
	press('p', enter, 'J') // open again, move Alpha down
	if got := order(); got != "Bravo,Alpha,Charlie" || m.cur != 1 {
		t.Fatalf("after move down: %s, cursor %d", got, m.cur)
	}
	press(tea.KeyPressMsg{Code: tea.KeyDown, Mod: tea.ModShift}) // shift+down: Alpha to the end
	if got := order(); got != "Bravo,Charlie,Alpha" || m.cur != 2 {
		t.Fatalf("after shift+down: %s, cursor %d", got, m.cur)
	}
	press('K', 'K', 'K') // to the top; the extra K is a no-op
	if got := order(); got != "Alpha,Bravo,Charlie" || m.cur != 0 {
		t.Fatalf("after moving up: %s, cursor %d", got, m.cur)
	}
	press('j', 'x') // remove Bravo
	if got := order(); got != "Alpha,Charlie" || len(m.list) != 2 {
		t.Fatalf("after remove: %s, list %q", got, m.list)
	}
	if !strings.Contains(ansi.ReplaceAllString(m.View().Content, ""), "Playlist: Mix") {
		t.Fatal("playlist title missing")
	}
	press(esc)
	if m.mode != "playlists" {
		t.Fatalf("esc from a playlist should go back to playlists, got %s", m.mode)
	}
}

var ansi = regexp.MustCompile("\x1b" + `\[[0-9;]*m`)

func TestTUIRender(t *testing.T) {
	if got := ansi.ReplaceAllString(fit(bold+"abcdef"+reset+"gh", 4), ""); got != "abcd" {
		t.Fatalf("fit: %q", got)
	}
	if rowID("2. [queued] 42: A - B") != "42" || rowID("7: A - B (C)") != "7" {
		t.Fatal("rowID")
	}
	m := &tui{mode: "main", w: 100, h: 30}
	st := tuiStatus{Stream: "stream.mp3: up", Repeat: "all", EQ: []float64{-2, 0, 1}, Duck: 0.25, Next: "8: X - Y"}
	st.Playing = &struct {
		ID                   int64
		Artist, Title, Album string
		Position, Duration   float64
	}{1, "Daft Punk", "One More Time", "Discovery", 60, 320}
	m.Update(dataMsg{st: st, queue: []string{"1. [queued] 8: X - Y", "2. [library] 9: Z - W"}})
	screen := ansi.ReplaceAllString(m.View().Content, "")
	for _, want := range []string{"ON AIR", "Daft Punk - One More Time", "1:00 / 5:20", "low -2", "> 1. [queued] 8: X - Y"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("screen lacks %q:\n%s", want, screen)
		}
	}
	idle := &tui{mode: "main", w: 100, h: 30}
	idle.Update(dataMsg{st: tuiStatus{Library: 3000, Scan: "scanning /music: 684 of ~3000 files (22%)"}})
	screen = ansi.ReplaceAllString(idle.View().Content, "")
	for _, want := range []string{"nothing playing", "library: 3000 tracks", "L play the whole library", "684 of ~3000"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("idle screen lacks %q:\n%s", want, screen)
		}
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	for _, r := range "daft" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if m.mode != "search" || m.input != "daft" || !m.typing {
		t.Fatalf("search input: mode %s input %q", m.mode, m.input)
	}
}

// A cover, red on top and blue below, draws as ▀ red-on-blue and sits at the right of the header.
func TestTUIArt(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 40, 40))
	for y := range 40 {
		for x := range 40 {
			img.Set(x, y, map[bool]color.Color{true: color.RGBA{255, 0, 0, 255}, false: color.RGBA{0, 0, 255, 255}}[y < 20])
		}
	}
	rows := halfBlocks(img, artRows)
	if len(rows) != artRows || !strings.Contains(rows[0], "38;2;255;0;0m\x1b[48;2;255;0;0m▀") ||
		!strings.Contains(rows[artRows-1], "38;2;0;0;255m\x1b[48;2;0;0;255m▀") {
		t.Fatalf("halfBlocks: %q", rows)
	}
	if got := ansi.ReplaceAllString(rows[0], ""); got != strings.Repeat("▀", 2*artRows) {
		t.Fatalf("width: %q", got)
	}
	m := &tui{mode: "main", w: 100, h: 30, art: rows}
	m.st.Playing = &struct {
		ID                   int64
		Artist, Title, Album string
		Position, Duration   float64
	}{1, "A", "B", "C", 0, 10}
	lines := strings.Split(ansi.ReplaceAllString(m.View().Content, ""), "\n")
	for i := range artRows {
		if l := []rune(lines[i]); len(l) != 100 || string(l[100-2*artRows:]) != strings.Repeat("▀", 2*artRows) {
			t.Fatalf("line %d: %q", i, lines[i])
		}
	}
	if strings.Contains(lines[artRows], "▀") {
		t.Fatalf("cover runs past the header: %q", lines[artRows])
	}
}
