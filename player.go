package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"
)

// Player decides what plays next. Liquidsoap asks via `next` (peek: nothing changes) and reports
// `event started <id>` (advance). So the queue is never consumed by a track that didn't play.
type Player struct {
	Queue   []int64 // explicit "up next", played before the context
	Ctx     Ctx
	Repeat  string // off | one | all
	Current int64
	Handed  int64 // given to Liquidsoap, not started yet
	FbPos   int   // position in the fallback playlist
	Started time.Time
	Skipped bool // current track was skipped (for history)

	ids []int64 // context tracks in play order, rebuilt from Ctx
}

type Ctx struct {
	Kind    string // playlist | folder | library | "" (none)
	Name    string // playlist name or folder path
	Shuffle bool
	Mix     bool // order by key and tempo (smart.go), on top of the shuffle
	Seed    uint64
	Pos     int // index into ids of the next track
}

func (d *Daemon) loadPlayer() {
	var s string
	d.getState("player", &s)
	json.Unmarshal([]byte(s), &d.p)
	if d.p.Repeat == "" {
		d.p.Repeat = "off"
	}
	d.p.Handed = 0
	d.p.ids, _ = d.ctxTracks(d.p.Ctx)
}

func (d *Daemon) savePlayer() {
	b, _ := json.Marshal(d.p)
	d.setState("player", string(b))
}

// ctxTracks lists a context's present tracks in play order (shuffled with the context's seed).
func (d *Daemon) ctxTracks(c Ctx) ([]int64, error) {
	var q string
	var args []any
	switch c.Kind {
	case "":
		return nil, nil
	case "playlist":
		var rule sql.NullString
		d.db.QueryRow(`SELECT rule FROM playlists WHERE name = ?`, c.Name).Scan(&rule)
		if rule.Valid {
			var err error
			if q, args, err = smartQuery(rule.String); err != nil {
				return nil, err
			}
			break
		}
		q, args = `SELECT pt.track_id FROM playlist_tracks pt JOIN playlists p ON p.id = pt.playlist_id
			JOIN tracks t ON t.id = pt.track_id WHERE p.name = ? AND t.missing = 0 ORDER BY pt.pos`, []any{c.Name}
	case "folder":
		q, args = `SELECT t.id FROM tracks t JOIN folders f ON f.id = t.folder_id
			WHERE t.missing = 0 AND (f.path || '/' || t.relpath) LIKE ? ESCAPE '\' ORDER BY f.path, t.relpath`,
			[]any{strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.TrimSuffix(c.Name, "/")) + "/%"}
	case "library":
		q = `SELECT t.id FROM tracks t JOIN folders f ON f.id = t.folder_id WHERE t.missing = 0 ORDER BY f.path, t.relpath`
	default:
		return nil, fmt.Errorf("unknown context %q", c.Kind)
	}
	ids, err := d.ids(q, args...)
	if c.Shuffle || c.Mix { // mix chains from a shuffled start, so each lap differs
		r := rand.New(rand.NewPCG(c.Seed, 0))
		r.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
	}
	if c.Mix && err == nil {
		info, err := d.mixInfos(ids)
		if err != nil {
			return nil, err
		}
		ids = mixOrder(ids, info)
	}
	return ids, err
}

func (d *Daemon) ids(q string, args ...any) ([]int64, error) {
	rows, err := d.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// peek returns the track that should play next, or 0 for none (stream ends). Caller holds d.mu.
func (d *Daemon) peek() int64 {
	p := &d.p
	if p.Repeat == "one" && p.Current != 0 {
		return p.Current
	}
	if len(p.Queue) > 0 {
		return p.Queue[0]
	}
	if p.Ctx.Kind != "" {
		if p.Ctx.Pos >= len(p.ids) && p.Repeat == "all" && len(p.ids) > 0 {
			p.Ctx.Pos, p.Ctx.Seed = 0, rand.Uint64() // new lap; reshuffle when shuffling
			p.ids, _ = d.ctxTracks(p.Ctx)
		}
		if p.Ctx.Pos < len(p.ids) {
			return p.ids[p.Ctx.Pos]
		}
	}
	return d.fallback()
}

func (d *Daemon) fallback() int64 {
	fb := d.cfg.Playback.Fallback
	if name, ok := strings.CutPrefix(fb, "playlist:"); ok {
		ids, _ := d.ctxTracks(Ctx{Kind: "playlist", Name: name})
		if len(ids) > 0 {
			return ids[d.p.FbPos%len(ids)]
		}
	} else if path, ok := strings.CutPrefix(fb, "track:"); ok {
		return d.trackByPath(path)
	}
	return 0
}

// advance records that id started playing. Caller holds d.mu.
func (d *Daemon) advance(id int64) {
	d.consume(id)
	d.p.Current, d.p.Handed, d.p.Started, d.p.Skipped = id, 0, time.Now(), false
	d.savePlayer()
}

// consume moves past id wherever it came from (queue, context or fallback). Caller holds d.mu.
func (d *Daemon) consume(id int64) {
	p := &d.p
	switch {
	case p.Repeat == "one" && id == p.Current:
	case len(p.Queue) > 0 && p.Queue[0] == id:
		p.Queue = p.Queue[1:]
	case p.Ctx.Kind != "" && p.Ctx.Pos < len(p.ids) && p.ids[p.Ctx.Pos] == id:
		p.Ctx.Pos++
	case id == d.fallback():
		p.FbPos++
	}
}

// resume puts an interrupted track (engine crash, daemon restart) back at the front of the queue.
func (d *Daemon) resume() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c := d.p.Current; c != 0 && d.p.Repeat != "one" && (len(d.p.Queue) == 0 || d.p.Queue[0] != c) {
		d.p.Queue = append([]int64{c}, d.p.Queue...)
	}
	d.p.Handed = 0 // a new engine starts empty
	d.savePlayer()
}

// changed is called after any queue/context/repeat change: if Liquidsoap already holds a track that
// is no longer next, tell it to ask again. Caller holds d.mu.
func (d *Daemon) changed() {
	if d.p.Handed != 0 && d.peek() != d.p.Handed {
		d.p.Handed = 0
		go d.liq("clidj.repick")
	}
	d.savePlayer()
}
