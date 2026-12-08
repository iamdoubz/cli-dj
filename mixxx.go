package main

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
)

// cmdImportMixxx: import.mixxx <mixxxdb.sqlite> map=<mixxx prefix>=<clidj prefix>
// Opens the Mixxx DB read-only. Tracks are matched to already-scanned clidj tracks by mapped path,
// so scan first. Imports BPM, key, loudness (ReplayGain), audible start/end (N60dB cue), duration,
// playlists (Auto DJ as "Auto DJ") and play history. Re-running refreshes values and playlists.
func (d *Daemon) cmdImportMixxx(r Req) (any, error) {
	from, to, ok := strings.Cut(r.Opts["map"], "=")
	if arg(r, 0) == "" || (r.Opts["map"] != "" && !ok) {
		return nil, errors.New(`import.mixxx <mixxxdb.sqlite> [map=/old/prefix=/new/prefix]`)
	}
	mx, err := sql.Open("sqlite", "file:"+filepath.ToSlash(arg(r, 0))+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer mx.Close()
	mapPath := func(p string) string {
		if rest, ok := strings.CutPrefix(p, from); ok && from != "" {
			return to + rest
		}
		return p
	}

	// 1. Track values. Mixxx library id -> clidj track id, for playlists and history below.
	rows, err := mx.Query(`SELECT l.id, tl.location, l.bpm, coalesce(l.key,''), l.replaygain, l.duration, l.samplerate, l.channels,
		c.position, c.length FROM library l JOIN track_locations tl ON tl.id = l.location
		LEFT JOIN cues c ON c.track_id = l.id AND c.type = 8 WHERE l.mixxx_deleted = 0`)
	if err != nil {
		return nil, fmt.Errorf("not a Mixxx database? %v", err)
	}
	type mt struct {
		mid          int64
		loc, key     string
		bpm, rg, dur float64
		sr, ch       int64
		pos, length  sql.NullFloat64
	}
	var all []mt
	for rows.Next() {
		var t mt
		var bpm, rg, dur sql.NullFloat64
		var sr, ch sql.NullInt64
		if err := rows.Scan(&t.mid, &t.loc, &bpm, &t.key, &rg, &dur, &sr, &ch, &t.pos, &t.length); err != nil {
			rows.Close()
			return nil, err
		}
		t.bpm, t.rg, t.dur, t.sr, t.ch = bpm.Float64, rg.Float64, dur.Float64, sr.Int64, ch.Int64
		all = append(all, t)
	}
	rows.Close()
	idmap := map[int64]int64{}
	var matched, unmatched int
	var sample []string
	tx, err := d.db.Begin()
	if err != nil {
		return nil, err
	}
	for _, t := range all {
		id := d.trackByPath(mapPath(t.loc))
		if id == 0 {
			unmatched++
			if len(sample) < 5 {
				sample = append(sample, mapPath(t.loc))
			}
			continue
		}
		matched++
		idmap[t.mid] = id
		nf := func(v float64, ok bool) any {
			if !ok {
				return nil
			}
			return v
		}
		lufs := nf(-18-20*math.Log10(t.rg), t.rg > 0) // ReplayGain 2.0 ratio vs a -18 LUFS reference
		var cueIn, cueOut any
		if t.pos.Valid && t.sr > 0 && t.ch > 0 { // cue positions are in samples (frames x channels)
			cueIn = t.pos.Float64 / float64(t.ch*t.sr)
			cueOut = (t.pos.Float64 + t.length.Float64) / float64(t.ch*t.sr)
		}
		key := any(nil)
		if t.key != "" {
			key = t.key
		}
		// Local analysis (Phase 2) wins over Mixxx; never overwrite it.
		if _, err := tx.Exec(`UPDATE tracks SET bpm = ?, key = ?, lufs = ?, cue_in = ?, cue_out = ?,
			duration = coalesce(?, duration), analysis_src = 'mixxx' WHERE id = ? AND coalesce(analysis_src, 'mixxx') = 'mixxx'`,
			nf(t.bpm, t.bpm > 0), key, lufs, cueIn, cueOut, nf(t.dur, t.dur > 0), id); err != nil {
			tx.Rollback()
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	// 2. Playlists (hidden=0 regular, 1 = Auto DJ queue) and history sessions (hidden=2).
	type pl struct {
		id     int64
		name   string
		hidden int
	}
	var pls []pl
	prows, err := mx.Query(`SELECT id, name, hidden FROM Playlists`)
	if err != nil {
		return nil, err
	}
	for prows.Next() {
		var p pl
		prows.Scan(&p.id, &p.name, &p.hidden)
		pls = append(pls, p)
	}
	prows.Close()
	var imported []string
	var plays int
	var histDone string
	d.getState("mixxx_history_imported", &histDone)
	for _, p := range pls {
		trows, err := mx.Query(`SELECT track_id, coalesce(pl_datetime_added, '') FROM PlaylistTracks WHERE playlist_id = ? ORDER BY position`, p.id)
		if err != nil {
			return nil, err
		}
		var ts []int64
		var at []string
		for trows.Next() {
			var mid int64
			var when string
			trows.Scan(&mid, &when)
			if id, ok := idmap[mid]; ok {
				ts, at = append(ts, id), append(at, when)
			}
		}
		trows.Close()
		switch p.hidden {
		case 0, 1:
			d.db.Exec(`INSERT OR IGNORE INTO playlists(name) VALUES (?)`, p.name)
			pid, _ := d.playlistID(p.name)
			d.db.Exec(`DELETE FROM playlist_tracks WHERE playlist_id = ?`, pid)
			if err := d.appendTracks(pid, ts); err != nil {
				return nil, err
			}
			imported = append(imported, fmt.Sprintf("%s (%d)", p.name, len(ts)))
		case 2:
			if histDone != "" {
				continue // history is imported once
			}
			tx, _ := d.db.Begin()
			for i, id := range ts {
				if at[i] != "" { // Mixxx stores UTC "YYYY-MM-DD HH:MM:SS"
					tx.Exec(`INSERT INTO history(track_id, started_at, ended_at) VALUES (?, ?, ?)`, id,
						strings.Replace(at[i], " ", "T", 1)+"Z", strings.Replace(at[i], " ", "T", 1)+"Z")
					plays++
				}
			}
			if err := tx.Commit(); err != nil {
				return nil, err
			}
		}
	}
	if plays > 0 {
		d.setState("mixxx_history_imported", "1")
	}
	return map[string]any{"matched": matched, "not_in_library": unmatched, "unmatched_examples": sample,
		"playlists": imported, "history_plays": plays}, nil
}
