package main

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Req is one command. The CLI sends positional args and key=value opts; a future HTTP transport
// (POST /cmd/<name>) sends the same JSON body to the same dispatcher.
type Req struct {
	Cmd  string            `json:"cmd"`
	Args []string          `json:"args,omitempty"`
	Opts map[string]string `json:"opts,omitempty"`
}

type Resp struct {
	OK    bool   `json:"ok"`
	Data  any    `json:"data,omitempty"`
	Error string `json:"error,omitempty"`
}

type Daemon struct {
	cfg    *Config
	db     *sql.DB
	mu     sync.Mutex // guards p
	scanMu sync.Mutex
	scanP  scanProgress
	p      Player
}

var commands = map[string]func(d *Daemon, r Req) (any, error){
	"status":              (*Daemon).cmdStatus,
	"next":                (*Daemon).cmdNext,
	"event":               (*Daemon).cmdEvent,
	"skip":                (*Daemon).cmdSkip,
	"next.set":            func(d *Daemon, r Req) (any, error) { return d.queueEdit(r, "front") },
	"queue.add":           func(d *Daemon, r Req) (any, error) { return d.queueEdit(r, "add") },
	"queue.remove":        func(d *Daemon, r Req) (any, error) { return d.queueEdit(r, "remove") },
	"queue.clear":         func(d *Daemon, r Req) (any, error) { return d.queueEdit(r, "clear") },
	"queue.list":          (*Daemon).cmdQueueList,
	"play.playlist":       func(d *Daemon, r Req) (any, error) { return d.play(r, "playlist") },
	"play.folder":         func(d *Daemon, r Req) (any, error) { return d.play(r, "folder") },
	"play.library":        func(d *Daemon, r Req) (any, error) { return d.play(r, "library") },
	"repeat":              (*Daemon).cmdRepeat,
	"playlist.list":       (*Daemon).cmdPlaylistList,
	"playlist.show":       (*Daemon).cmdPlaylistShow,
	"playlist.create":     (*Daemon).cmdPlaylistCreate,
	"playlist.smart":      (*Daemon).cmdPlaylistSmart,
	"playlist.delete":     (*Daemon).cmdPlaylistDelete,
	"playlist.add":        (*Daemon).cmdPlaylistAdd,
	"playlist.remove":     (*Daemon).cmdPlaylistRemove,
	"playlist.move":       (*Daemon).cmdPlaylistMove,
	"playlist.import-m3u": (*Daemon).cmdImportM3U,
	"playlist.export-m3u": (*Daemon).cmdExportM3U,
	"library.search":      (*Daemon).cmdSearch,
	"scan":                (*Daemon).cmdScan,
	"import.mixxx":        (*Daemon).cmdImportMixxx,
	"eq.set":              (*Daemon).cmdEQ,
	"voice.duck":          (*Daemon).cmdDuck,
	"transition":          (*Daemon).cmdTransition,
	"stream.start":        func(d *Daemon, r Req) (any, error) { return d.liq("clidj.stream start") },
	"stream.stop":         func(d *Daemon, r Req) (any, error) { return d.liq("clidj.stream stop") },
	"history":             (*Daemon).cmdHistory,
	"analyze.status":      (*Daemon).cmdAnalyzeStatus,
	"analyze.redo":        (*Daemon).cmdAnalyzeRedo,
	"track.art":           (*Daemon).cmdTrackArt, // for the TUI: cover image bytes (base64 in JSON), null if none
}

func (d *Daemon) serve(sock string) error {
	os.Remove(sock)
	os.MkdirAll(filepath.Dir(sock), 0o755)
	l, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	os.Chmod(sock, 0o660)
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		go func() {
			defer c.Close()
			sc := bufio.NewScanner(c)
			sc.Buffer(nil, 1<<20)
			enc := json.NewEncoder(c)
			for sc.Scan() {
				var r Req
				resp := Resp{}
				if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
					resp.Error = err.Error()
				} else if f, ok := commands[r.Cmd]; !ok {
					resp.Error = "unknown command " + strconv.Quote(r.Cmd) + " (try: clidj help)"
				} else if data, err := f(d, r); err != nil {
					resp.Error = err.Error()
				} else {
					resp.OK, resp.Data = true, data
				}
				if err := enc.Encode(resp); err != nil { // never leave the client without an answer
					enc.Encode(Resp{Error: "bad reply: " + err.Error()})
				}
			}
		}()
	}
}

func arg(r Req, i int) string {
	if i < len(r.Args) {
		return r.Args[i]
	}
	return ""
}

func ids(args []string) ([]int64, error) {
	var out []int64
	for _, a := range args {
		id, err := strconv.ParseInt(a, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("not a track id: %q (find ids with: clidj library.search <words>)", a)
		}
		out = append(out, id)
	}
	return out, nil
}

// ---- playback ----

type Plan struct {
	ID     int64   `json:"id"`
	Path   string  `json:"path"`
	Gain   float64 `json:"gain"` // dB, loudness normalization
	CueIn  float64 `json:"cue_in"`
	CueOut float64 `json:"cue_out"` // 0 = end of file
	Title  string  `json:"title"`
	Artist string  `json:"artist"`
	Album  string  `json:"album"`
	// Local beat anchors (PLAN.md section 12), for beatmatching; 0 = unknown -> plain crossfade.
	BpmIn   float64 `json:"bpm_in"`
	BeatIn  float64 `json:"beat_in"`
	BpmOut  float64 `json:"bpm_out"`
	BeatOut float64 `json:"beat_out"`
}

// cmdNext is called by Liquidsoap ~20 s before it needs the next track. id 0 = nothing to play.
func (d *Daemon) cmdNext(Req) (any, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for range 100 { // skip tracks that vanished since they were queued
		id := d.peek()
		if id == 0 {
			return Plan{}, nil
		}
		t, err := d.track(id)
		if err == nil {
			if _, err = os.Stat(t.Path); err == nil {
				d.p.Handed = id
				pl := Plan{ID: id, Path: t.Path, CueIn: t.CueIn.Float64, CueOut: t.CueOut.Float64, Title: t.Title, Artist: t.Artist, Album: t.Album,
					BpmIn: t.Beats[0], BeatIn: t.Beats[1], BpmOut: t.Beats[2], BeatOut: t.Beats[3]}
				if t.LUFS.Valid { // ponytail: unanalyzed tracks play at 0 dB until the Phase 2 analyzer covers them
					pl.Gain = math.Max(-20, math.Min(10, d.cfg.Playback.LoudnessTarget-t.LUFS.Float64))
				}
				return pl, nil
			}
		}
		log.Printf("next: track %d unplayable (%v), skipping", id, err)
		if d.p.Repeat == "one" && id == d.p.Current {
			return Plan{}, nil
		}
		d.consume(id)
	}
	return Plan{}, nil
}

// cmdEvent, from Liquidsoap: `event started <id> [duration]` when a track becomes audible,
// `event idle` when nothing is left to play (the stream has stopped).
func (d *Daemon) cmdEvent(r Req) (any, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now().UTC().Format(time.RFC3339)
	d.db.Exec(`UPDATE history SET ended_at = ?, skipped = ? WHERE id = (SELECT max(id) FROM history) AND ended_at IS NULL`, now, d.p.Skipped)
	switch arg(r, 0) {
	case "idle":
		d.p.Current = 0
		d.savePlayer()
		writeArt(d.cfg.Daemon.NowPlaying, nil)
		writeAtomic(d.cfg.Daemon.NowPlaying, []byte("{}"))
		return "ok", nil
	case "started":
	default:
		return nil, fmt.Errorf("unknown event %q", arg(r, 0))
	}
	id, err := strconv.ParseInt(arg(r, 1), 10, 64)
	if err != nil {
		return nil, err
	}
	dur, _ := strconv.ParseFloat(arg(r, 2), 64)
	d.db.Exec(`INSERT INTO history(track_id, started_at) VALUES (?, ?)`, id, now)
	if dur > 0 && !math.IsInf(dur, 0) { // Liquidsoap says inf/nan while it doesn't know yet
		d.db.Exec(`UPDATE tracks SET duration = ? WHERE id = ? AND duration IS NULL`, dur, id)
	}
	d.advance(id)
	if t, err := d.track(id); err == nil {
		art := writeArt(d.cfg.Daemon.NowPlaying, coverArt(t.Path)) // before the JSON that names it
		b, _ := json.Marshal(map[string]any{"title": t.Title, "artist": t.Artist, "album": t.Album,
			"duration": math.Round(t.Duration.Float64*10) / 10, "started_at": now, "art": art})
		writeAtomic(d.cfg.Daemon.NowPlaying, b)
		log.Printf("now playing: %s - %s", t.Artist, t.Title)
	}
	return "ok", nil
}

func writeAtomic(path string, b []byte) {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err == nil {
		os.Rename(tmp, path)
	}
}

func (d *Daemon) cmdTrackArt(r Req) (any, error) {
	id, err := strconv.ParseInt(arg(r, 0), 10, 64)
	if err != nil {
		return nil, err
	}
	t, err := d.track(id)
	if err != nil {
		return nil, err
	}
	return coverArt(t.Path), nil
}

// writeArt writes the cover next to the now-playing file (now-playing.jpg or .png, by content),
// removes the other one, and returns its file name for the JSON. No cover: removes both, returns "".
func writeArt(nowPlaying string, b []byte) string {
	base := strings.TrimSuffix(nowPlaying, filepath.Ext(nowPlaying))
	ext := ".jpg"
	if len(b) > 3 && string(b[:4]) == "\x89PNG" {
		ext = ".png"
	}
	for _, e := range []string{".jpg", ".png"} {
		if b == nil || e != ext {
			os.Remove(base + e)
		}
	}
	if b == nil {
		return ""
	}
	writeAtomic(base+ext, b)
	return filepath.Base(base + ext)
}

func (d *Daemon) cmdSkip(Req) (any, error) {
	out, err := d.liq("clidj.skip")
	if err != nil || out != "ok" { // "busy": a transition is already under way
		return out, err
	}
	d.mu.Lock()
	d.p.Skipped = true
	d.mu.Unlock()
	return out, nil
}

func (d *Daemon) cmdStatus(Req) (any, error) {
	s := map[string]any{"stream": "engine not reachable"}
	// Ask the engine before taking d.mu: the engine may itself be waiting on d.mu (clidj event).
	if out, err := d.liq("clidj.status"); err == nil {
		s["stream"] = out
	}
	var lib int
	d.db.QueryRow(`SELECT count(*) FROM tracks WHERE missing = 0`).Scan(&lib)
	s["library"] = lib
	d.mu.Lock()
	defer d.mu.Unlock()
	s["repeat"], s["queue"], s["context"] = d.p.Repeat, len(d.p.Queue), d.p.Ctx.Kind
	s["eq"] = []float64{d.cfg.EQ.Low, d.cfg.EQ.Mid, d.cfg.EQ.High}
	s["duck"] = d.cfg.Voice.Duck
	s["transition"] = d.transition()
	if sc := d.scanP.String(); sc != "" {
		s["scan"] = sc
	}
	if d.p.Ctx.Kind != "" {
		s["context"] = fmt.Sprintf("%s %s (%d/%d, shuffle %v, mix %v)", d.p.Ctx.Kind, d.p.Ctx.Name, d.p.Ctx.Pos, len(d.p.ids), d.p.Ctx.Shuffle, d.p.Ctx.Mix)
	}
	if t, err := d.track(d.p.Current); err == nil {
		s["playing"] = map[string]any{"id": t.ID, "artist": t.Artist, "title": t.Title, "album": t.Album,
			"position": math.Round(time.Since(d.p.Started).Seconds()), "duration": math.Round(t.Duration.Float64)}
	}
	if next := d.peek(); next != 0 {
		if t, err := d.track(next); err == nil {
			s["next"] = fmt.Sprintf("%d: %s - %s", t.ID, t.Artist, t.Title)
		}
	}
	return s, nil
}

func (d *Daemon) queueEdit(r Req, op string) (any, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch op {
	case "add", "front":
		add, err := ids(r.Args)
		if err != nil || len(add) == 0 {
			return nil, errors.Join(err, errors.New("give one or more track ids"))
		}
		for _, id := range add {
			if _, err := d.track(id); err != nil {
				return nil, fmt.Errorf("no track %d", id)
			}
		}
		if op == "front" {
			d.p.Queue = append(add, d.p.Queue...)
		} else {
			d.p.Queue = append(d.p.Queue, add...)
		}
	case "remove":
		i, err := strconv.Atoi(arg(r, 0))
		if err != nil || i < 1 || i > len(d.p.Queue) {
			return nil, fmt.Errorf("give a queue position 1..%d", len(d.p.Queue))
		}
		d.p.Queue = append(d.p.Queue[:i-1], d.p.Queue[i:]...)
	case "clear":
		d.p.Queue = nil
	}
	d.changed()
	return len(d.p.Queue), nil
}

func (d *Daemon) cmdQueueList(Req) (any, error) {
	d.mu.Lock()
	q, kind := append([]int64(nil), d.p.Queue...), d.p.Ctx.Kind
	if kind != "" { // also show the next few from the context
		for i := d.p.Ctx.Pos; i < len(d.p.ids) && i < d.p.Ctx.Pos+10; i++ {
			q = append(q, -d.p.ids[i])
		}
	}
	d.mu.Unlock()
	var out []string
	for i, id := range q {
		from := "queued" // added by you; the rest come from what's playing: library, playlist or folder
		if id < 0 {
			id, from = -id, kind
		}
		if t, err := d.track(id); err == nil {
			out = append(out, fmt.Sprintf("%d. [%s] %d: %s - %s", i+1, from, id, t.Artist, t.Title))
		}
	}
	return out, nil
}

func (d *Daemon) play(r Req, kind string) (any, error) {
	on := func(k string) bool { return r.Opts[k] == "on" || r.Opts[k] == "true" }
	c := Ctx{Kind: kind, Name: arg(r, 0), Shuffle: on("shuffle"), Mix: on("mix"), Seed: rand.Uint64()}
	if kind != "library" && c.Name == "" {
		return nil, fmt.Errorf("give a %s name", kind)
	}
	got, err := d.ctxTracks(c)
	if err != nil {
		return nil, err
	}
	if len(got) == 0 {
		return nil, fmt.Errorf("no playable tracks in %s %s", kind, c.Name)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.p.Ctx, d.p.ids = c, got
	d.changed()
	return fmt.Sprintf("playing %s %s: %d tracks (after the %d queued); shuffle %v, mix %v", kind, c.Name, len(got), len(d.p.Queue), c.Shuffle, c.Mix), nil
}

func (d *Daemon) cmdRepeat(r Req) (any, error) {
	m := arg(r, 0)
	if m != "off" && m != "one" && m != "all" {
		return nil, errors.New("repeat off|one|all")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.p.Repeat = m
	d.changed()
	return m, nil
}

// ---- playlists ----

func (d *Daemon) playlistID(name string) (int64, error) {
	var id int64
	err := d.db.QueryRow(`SELECT id FROM playlists WHERE name = ?`, name).Scan(&id)
	if err == sql.ErrNoRows {
		err = fmt.Errorf("no playlist %q", name)
	}
	return id, err
}

func (d *Daemon) cmdPlaylistList(Req) (any, error) {
	rows, err := d.db.Query(`SELECT p.name, count(pt.track_id), p.rule IS NOT NULL FROM playlists p LEFT JOIN playlist_tracks pt ON pt.playlist_id = p.id GROUP BY p.id ORDER BY p.name`)
	if err != nil {
		return nil, err
	}
	var out []string
	var smart []int
	for rows.Next() {
		var n string
		var c int
		var isSmart bool
		rows.Scan(&n, &c, &isSmart)
		if isSmart {
			smart = append(smart, len(out))
		}
		out = append(out, fmt.Sprintf("%s (%d)", n, c))
	}
	rows.Close()
	for _, i := range smart { // count by running the rule (after rows.Close: one connection is enough)
		n := playlistName(out[i])
		got, _ := d.ctxTracks(Ctx{Kind: "playlist", Name: n})
		out[i] = fmt.Sprintf("%s (smart, %d)", n, len(got))
	}
	return out, nil
}

func (d *Daemon) cmdPlaylistShow(r Req) (any, error) {
	pid, err := d.playlistID(arg(r, 0))
	if err != nil {
		return nil, err
	}
	if rule := d.playlistRule(pid); rule != "" {
		got, err := d.ctxTracks(Ctx{Kind: "playlist", Name: arg(r, 0)})
		if err != nil {
			return nil, err
		}
		out := []string{"rule: " + rule}
		for i, id := range got {
			if t, err := d.track(id); err == nil {
				out = append(out, fmt.Sprintf("%d. %d: %s - %s", i+1, id, t.Artist, t.Title))
			}
		}
		return out, nil
	}
	rows, err := d.db.Query(`SELECT pt.pos, t.id, coalesce(t.artist,''), coalesce(t.title,''), t.missing FROM playlist_tracks pt
		JOIN tracks t ON t.id = pt.track_id WHERE pt.playlist_id = ? ORDER BY pt.pos`, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var pos, id, missing int64
		var a, t string
		rows.Scan(&pos, &id, &a, &t, &missing)
		m := ""
		if missing != 0 {
			m = " (missing)"
		}
		out = append(out, fmt.Sprintf("%d. %d: %s - %s%s", pos, id, a, t, m))
	}
	return out, nil
}

func (d *Daemon) cmdPlaylistCreate(r Req) (any, error) {
	if arg(r, 0) == "" {
		return nil, errors.New("give a name")
	}
	_, err := d.db.Exec(`INSERT INTO playlists(name) VALUES (?)`, arg(r, 0))
	return "created", err
}

// playlist.smart <name> field=value...: create a smart playlist, or change its rule. See smartWhere.
func (d *Daemon) cmdPlaylistSmart(r Req) (any, error) {
	name := arg(r, 0)
	if name == "" {
		return nil, errors.New("playlist.smart <name> genre=house bpm=118..124 key=8A,9A notplayed=3d ...")
	}
	if _, _, err := smartWhere(r.Opts); err != nil {
		return nil, err
	}
	if pid, err := d.playlistID(name); err == nil && d.playlistRule(pid) == "" {
		return nil, fmt.Errorf("%q is a normal playlist: pick another name", name)
	}
	b, _ := json.Marshal(r.Opts)
	if _, err := d.db.Exec(`INSERT INTO playlists(name, rule) VALUES (?, ?) ON CONFLICT(name) DO UPDATE SET rule = excluded.rule`, name, string(b)); err != nil {
		return nil, err
	}
	got, err := d.ctxTracks(Ctx{Kind: "playlist", Name: name})
	return fmt.Sprintf("smart playlist %s: %d tracks now", name, len(got)), err
}

// playlistRule is a smart playlist's rule as field=value words, "" for a normal playlist.
func (d *Daemon) playlistRule(pid int64) string {
	var js sql.NullString
	d.db.QueryRow(`SELECT rule FROM playlists WHERE id = ?`, pid).Scan(&js)
	var rule map[string]string
	if json.Unmarshal([]byte(js.String), &rule) != nil {
		return ""
	}
	var w []string
	for k, v := range rule {
		w = append(w, k+"="+v)
	}
	slices.Sort(w)
	return strings.Join(w, " ")
}

// editablePlaylist is playlistID for commands that change the stored tracks: smart playlists have none.
func (d *Daemon) editablePlaylist(name string) (int64, error) {
	pid, err := d.playlistID(name)
	if err == nil && d.playlistRule(pid) != "" {
		err = fmt.Errorf("%q is a smart playlist: its tracks come from its rule (change it with playlist.smart)", name)
	}
	return pid, err
}

func (d *Daemon) cmdPlaylistDelete(r Req) (any, error) {
	pid, err := d.playlistID(arg(r, 0))
	if err != nil {
		return nil, err
	}
	d.db.Exec(`DELETE FROM playlist_tracks WHERE playlist_id = ?`, pid)
	_, err = d.db.Exec(`DELETE FROM playlists WHERE id = ?`, pid)
	return "deleted", err
}

func (d *Daemon) appendTracks(pid int64, tracks []int64) error {
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	var pos int64
	tx.QueryRow(`SELECT coalesce(max(pos), 0) FROM playlist_tracks WHERE playlist_id = ?`, pid).Scan(&pos)
	for _, id := range tracks {
		pos++
		if _, err := tx.Exec(`INSERT INTO playlist_tracks(playlist_id, pos, track_id) VALUES (?,?,?)`, pid, pos, id); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func (d *Daemon) cmdPlaylistAdd(r Req) (any, error) {
	pid, err := d.editablePlaylist(arg(r, 0))
	if err != nil {
		return nil, err
	}
	add, err := ids(r.Args[1:])
	if err != nil {
		return nil, err
	}
	return len(add), d.appendTracks(pid, add)
}

func (d *Daemon) cmdPlaylistRemove(r Req) (any, error) {
	pid, err := d.editablePlaylist(arg(r, 0))
	if err != nil {
		return nil, err
	}
	pos, err := strconv.Atoi(arg(r, 1))
	if err != nil {
		return nil, errors.New("playlist.remove <name> <position>")
	}
	tx, _ := d.db.Begin()
	tx.Exec(`DELETE FROM playlist_tracks WHERE playlist_id = ? AND pos = ?`, pid, pos)
	tx.Exec(`UPDATE playlist_tracks SET pos = -(pos - 1) WHERE playlist_id = ? AND pos > ?`, pid, pos) // two steps: keep (id, pos) unique
	tx.Exec(`UPDATE playlist_tracks SET pos = -pos WHERE playlist_id = ? AND pos < 0`, pid)
	return "removed", tx.Commit()
}

// playlist.move <name> <from> <to>: positions as playlist.show prints them. Renumbers the playlist 1..n.
func (d *Daemon) cmdPlaylistMove(r Req) (any, error) {
	pid, err := d.editablePlaylist(arg(r, 0))
	if err != nil {
		return nil, err
	}
	from, e1 := strconv.Atoi(arg(r, 1))
	to, e2 := strconv.Atoi(arg(r, 2))
	if e1 != nil || e2 != nil {
		return nil, errors.New("playlist.move <name> <from position> <to position>")
	}
	tx, err := d.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT pos, track_id FROM playlist_tracks WHERE playlist_id = ? ORDER BY pos`, pid)
	if err != nil {
		return nil, err
	}
	var ids []int64
	fi, ti := -1, -1
	for rows.Next() {
		var pos, id int64
		rows.Scan(&pos, &id)
		if pos == int64(from) {
			fi = len(ids)
		}
		if pos == int64(to) {
			ti = len(ids)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if fi < 0 || ti < 0 {
		return nil, fmt.Errorf("no position %d or %d in %q", from, to, arg(r, 0))
	}
	id := ids[fi]
	ids = slices.Insert(slices.Delete(ids, fi, fi+1), ti, id)
	if _, err := tx.Exec(`DELETE FROM playlist_tracks WHERE playlist_id = ?`, pid); err != nil {
		return nil, err
	}
	for i, id := range ids {
		if _, err := tx.Exec(`INSERT INTO playlist_tracks(playlist_id, pos, track_id) VALUES (?,?,?)`, pid, i+1, id); err != nil {
			return nil, err
		}
	}
	return "moved", tx.Commit()
}

// import-m3u <name> <file>: entries are absolute paths, or relative to the M3U's folder.
func (d *Daemon) cmdImportM3U(r Req) (any, error) {
	name, file := arg(r, 0), arg(r, 1)
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var add []int64
	var unknown []string
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(strings.TrimPrefix(l, "\ufeff"))
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		if !filepath.IsAbs(l) && !strings.HasPrefix(l, "/") {
			l = filepath.Join(filepath.Dir(file), l)
		}
		if id := d.trackByPath(l); id != 0 {
			add = append(add, id)
		} else {
			unknown = append(unknown, l)
		}
	}
	d.db.Exec(`INSERT OR IGNORE INTO playlists(name) VALUES (?)`, name)
	pid, err := d.editablePlaylist(name)
	if err != nil {
		return nil, err
	}
	if err := d.appendTracks(pid, add); err != nil {
		return nil, err
	}
	return map[string]any{"added": len(add), "not_in_library": unknown}, nil
}

func (d *Daemon) cmdExportM3U(r Req) (any, error) {
	pid, err := d.editablePlaylist(arg(r, 0))
	if err != nil {
		return nil, err
	}
	rows, err := d.db.Query(`SELECT f.path || '/' || t.relpath FROM playlist_tracks pt JOIN tracks t ON t.id = pt.track_id
		JOIN folders f ON f.id = t.folder_id WHERE pt.playlist_id = ? ORDER BY pt.pos`, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sb strings.Builder
	sb.WriteString("#EXTM3U\n")
	n := 0
	for rows.Next() {
		var p string
		rows.Scan(&p)
		sb.WriteString(p + "\n")
		n++
	}
	return n, os.WriteFile(arg(r, 1), []byte(sb.String()), 0o644)
}

// ---- library ----

func (d *Daemon) cmdSearch(r Req) (any, error) {
	var terms []string
	for _, w := range strings.Fields(strings.Join(r.Args, " ")) {
		terms = append(terms, `"`+strings.ReplaceAll(w, `"`, `""`)+`"*`) // quoted prefix terms: user text never parses as FTS syntax
	}
	if len(terms) == 0 {
		return nil, errors.New("library.search <words>")
	}
	rows, err := d.db.Query(`SELECT t.id, coalesce(t.artist,''), coalesce(t.title,''), coalesce(t.album,''), t.bpm, t.key
		FROM tracks_fts JOIN tracks t ON t.id = tracks_fts.rowid WHERE tracks_fts MATCH ? AND t.missing = 0 ORDER BY rank LIMIT 50`,
		strings.Join(terms, " "))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id int64
		var a, t, al string
		var bpm sql.NullFloat64
		var key sql.NullString
		rows.Scan(&id, &a, &t, &al, &bpm, &key)
		extra := ""
		if bpm.Valid {
			extra = fmt.Sprintf("  [%.1f BPM %s]", bpm.Float64, key.String)
		}
		out = append(out, fmt.Sprintf("%d: %s - %s (%s)%s", id, a, t, al, extra))
	}
	return out, nil
}

func (d *Daemon) cmdScan(r Req) (any, error) {
	d.scanMu.Lock()
	defer d.scanMu.Unlock()
	var out []any
	for _, f := range d.cfg.Folders {
		if arg(r, 0) != "" && arg(r, 0) != f.Path {
			continue
		}
		res, err := d.scanFolder(f.Path)
		if err != nil {
			return out, err
		}
		out = append(out, res)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no configured folder %q", arg(r, 0))
	}
	return out, nil
}

// ---- mixing ----

func (d *Daemon) cmdEQ(r Req) (any, error) {
	eq := &d.cfg.EQ
	for k, v := range r.Opts {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f < -40 || f > 12 {
			return nil, fmt.Errorf("%s: give dB between -40 and +12", k)
		}
		switch k {
		case "low":
			eq.Low = f
		case "mid":
			eq.Mid = f
		case "high":
			eq.High = f
		default:
			return nil, errors.New("eq.set low=<dB> mid=<dB> high=<dB>")
		}
	}
	d.setState("eq", fmt.Sprintf("%g %g %g", eq.Low, eq.Mid, eq.High))
	return d.liq(fmt.Sprintf("clidj.eq %g %g %g", eq.Low, eq.Mid, eq.High))
}

func (d *Daemon) cmdDuck(r Req) (any, error) {
	f, err := strconv.ParseFloat(arg(r, 0), 64)
	if err != nil || f < 0 || f > 1 {
		return nil, errors.New("voice.duck <0..1>: music level while you talk")
	}
	d.cfg.Voice.Duck = f
	d.setState("duck", arg(r, 0))
	return d.liq("clidj.duck " + arg(r, 0))
}

// transition: beatmatch (when both tracks have beat anchors, else a crossfade) or always crossfade.
// Takes effect at the next track change; one already under way finishes as it started.
func (d *Daemon) cmdTransition(r Req) (any, error) {
	pb := &d.cfg.Playback
	d.mu.Lock() // status reads these under d.mu
	on, beats, xf := pb.BeatmatchOn, pb.Beatmatch, pb.Crossfade
	d.mu.Unlock()
	switch arg(r, 0) {
	case "":
	case "beatmatch":
		on = true
	case "crossfade":
		on = false
	case "toggle":
		on = !on
	default:
		return nil, errors.New("transition [beatmatch|crossfade|toggle] [beats=<n>] [crossfade=<seconds>]")
	}
	for k, v := range r.Opts {
		var err error
		switch k {
		case "beats":
			if beats, err = strconv.Atoi(v); err == nil && (beats < 1 || beats > 64) {
				err = errors.New("out of range")
			}
		case "crossfade":
			if xf, err = strconv.ParseFloat(v, 64); err == nil && (xf <= 0 || xf > 30) {
				err = errors.New("out of range")
			}
		default:
			err = errors.New("unknown option")
		}
		if err != nil {
			return nil, fmt.Errorf("%s=%s: give beats=1..64, crossfade=0.1..30 seconds", k, v)
		}
	}
	d.mu.Lock()
	pb.BeatmatchOn, pb.Beatmatch, pb.Crossfade = on, beats, xf // also what a restarted engine gets
	now := d.transition()
	d.mu.Unlock()
	if len(r.Args) > 0 || len(r.Opts) > 0 {
		d.setState("transition", fmt.Sprintf("%t %d %g", on, beats, xf))
		b := 0
		if on {
			b = beats
		}
		if _, err := d.liq(fmt.Sprintf("clidj.transition %d %g", b, xf)); err != nil {
			return nil, err
		}
	}
	return now, nil
}

func (d *Daemon) transition() string {
	pb := d.cfg.Playback
	if pb.BeatmatchOn {
		return fmt.Sprintf("beatmatch %d beats (crossfade %g s when it can't)", pb.Beatmatch, pb.Crossfade)
	}
	return fmt.Sprintf("crossfade %g s", pb.Crossfade)
}

// ---- analysis (done by the separate analyzer worker, analyzer/clidj_analyzer.py) ----

func (d *Daemon) cmdAnalyzeStatus(Req) (any, error) {
	var total, done, bpm, key, lufs, anchors int
	err := d.db.QueryRow(`SELECT count(*), count(analyzed), count(bpm), count(key), count(lufs), count(intro_beat)
		FROM tracks WHERE missing = 0`).Scan(&total, &done, &bpm, &key, &lufs, &anchors)
	return map[string]int{"tracks": total, "analyzed": done, "pending": total - done,
		"with_bpm": bpm, "with_key": key, "with_loudness": lufs, "with_beat_anchors": anchors}, err
}

// analyze.redo <id>... | all: forget local analysis so the worker redoes it. Mixxx values are kept.
func (d *Daemon) cmdAnalyzeRedo(r Req) (any, error) {
	const local = `UPDATE tracks SET analyzed = NULL, intro_bpm = NULL, intro_beat = NULL, outro_bpm = NULL, outro_beat = NULL,
		bpm = CASE WHEN analysis_src = 'local' THEN NULL ELSE bpm END, key = CASE WHEN analysis_src = 'local' THEN NULL ELSE key END,
		lufs = CASE WHEN analysis_src = 'local' THEN NULL ELSE lufs END, cue_in = CASE WHEN analysis_src = 'local' THEN NULL ELSE cue_in END,
		cue_out = CASE WHEN analysis_src = 'local' THEN NULL ELSE cue_out END,
		analysis_src = CASE WHEN analysis_src = 'local' THEN NULL ELSE analysis_src END`
	if arg(r, 0) == "all" {
		res, err := d.db.Exec(local)
		if err != nil {
			return nil, err
		}
		n, _ := res.RowsAffected()
		return n, nil
	}
	redo, err := ids(r.Args)
	if err != nil || len(redo) == 0 {
		return nil, errors.Join(err, errors.New("analyze.redo <id>... | all"))
	}
	for _, id := range redo {
		if _, err := d.db.Exec(local+` WHERE id = ?`, id); err != nil {
			return nil, err
		}
	}
	return len(redo), nil
}

func (d *Daemon) cmdHistory(r Req) (any, error) {
	since := r.Opts["since"]
	if since == "" {
		since = time.Now().Add(-24 * time.Hour).UTC().Format(time.RFC3339)
	}
	rows, err := d.db.Query(`SELECT h.started_at, h.skipped, coalesce(t.artist,''), coalesce(t.title,'') FROM history h
		JOIN tracks t ON t.id = h.track_id WHERE h.started_at >= ? ORDER BY h.started_at DESC LIMIT 500`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var at, a, t string
		var sk bool
		rows.Scan(&at, &sk, &a, &t)
		if sk {
			t += " (skipped)"
		}
		out = append(out, fmt.Sprintf("%s  %s - %s", at, a, t))
	}
	return out, nil
}
