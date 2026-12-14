package main

import (
	"database/sql"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS folders(id INTEGER PRIMARY KEY, path TEXT UNIQUE NOT NULL);
CREATE TABLE IF NOT EXISTS tracks(
  id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, relpath TEXT NOT NULL,
  size INTEGER, mtime INTEGER, missing INTEGER NOT NULL DEFAULT 0,
  title TEXT, artist TEXT, album TEXT, genre TEXT, duration REAL,
  bpm REAL, key TEXT, lufs REAL, cue_in REAL, cue_out REAL,
  intro_bpm REAL, intro_beat REAL, outro_bpm REAL, outro_beat REAL,  -- local beat anchors (PLAN.md section 12)
  analysis_src TEXT,  -- mixxx | local
  analyzed INTEGER,   -- analyzer version that last processed the track (analyzer/clidj_analyzer.py)
  UNIQUE(folder_id, relpath));
CREATE VIRTUAL TABLE IF NOT EXISTS tracks_fts USING fts5(title, artist, album, content='tracks', content_rowid='id');
CREATE TRIGGER IF NOT EXISTS tracks_ai AFTER INSERT ON tracks BEGIN
  INSERT INTO tracks_fts(rowid, title, artist, album) VALUES (new.id, new.title, new.artist, new.album); END;
CREATE TRIGGER IF NOT EXISTS tracks_ad AFTER DELETE ON tracks BEGIN
  INSERT INTO tracks_fts(tracks_fts, rowid, title, artist, album) VALUES ('delete', old.id, old.title, old.artist, old.album); END;
CREATE TRIGGER IF NOT EXISTS tracks_au AFTER UPDATE OF title, artist, album ON tracks BEGIN
  INSERT INTO tracks_fts(tracks_fts, rowid, title, artist, album) VALUES ('delete', old.id, old.title, old.artist, old.album);
  INSERT INTO tracks_fts(rowid, title, artist, album) VALUES (new.id, new.title, new.artist, new.album); END;
CREATE TABLE IF NOT EXISTS playlists(id INTEGER PRIMARY KEY, name TEXT UNIQUE NOT NULL);
CREATE TABLE IF NOT EXISTS playlist_tracks(playlist_id INTEGER NOT NULL, pos INTEGER NOT NULL, track_id INTEGER NOT NULL,
  PRIMARY KEY(playlist_id, pos));
CREATE TABLE IF NOT EXISTS history(id INTEGER PRIMARY KEY, track_id INTEGER NOT NULL, started_at TEXT NOT NULL,
  ended_at TEXT, skipped INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS history_started ON history(started_at);
CREATE TABLE IF NOT EXISTS state(key TEXT PRIMARY KEY, value TEXT);
`

func openDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		return nil, err
	}
	// Added in 0.0.11: a smart playlist's rule (JSON field->value, smart.go); NULL = a normal playlist.
	if _, err := db.Exec(`ALTER TABLE playlists ADD COLUMN rule TEXT`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
		return nil, err
	}
	return db, nil
}

type Track struct {
	ID                   int64
	Path                 string
	Title, Artist, Album string
	Duration, LUFS       sql.NullFloat64
	CueIn, CueOut        sql.NullFloat64
	Beats                [4]float64 // intro bpm, intro beat, outro bpm, outro beat; 0 = not analyzed
}

func (d *Daemon) track(id int64) (*Track, error) {
	t := &Track{ID: id}
	var dir, rel string
	err := d.db.QueryRow(`SELECT f.path, t.relpath, coalesce(t.title,''), coalesce(t.artist,''), coalesce(t.album,''),
		t.duration, t.lufs, t.cue_in, t.cue_out, coalesce(t.intro_bpm,0), coalesce(t.intro_beat,0), coalesce(t.outro_bpm,0),
		coalesce(t.outro_beat,0) FROM tracks t JOIN folders f ON f.id = t.folder_id WHERE t.id = ?`, id).
		Scan(&dir, &rel, &t.Title, &t.Artist, &t.Album, &t.Duration, &t.LUFS, &t.CueIn, &t.CueOut,
			&t.Beats[0], &t.Beats[1], &t.Beats[2], &t.Beats[3])
	t.Path = dir + "/" + rel
	return t, err
}

// trackByPath maps an absolute path to a library track id (0 if it isn't in the library).
func (d *Daemon) trackByPath(p string) int64 {
	p = filepath.ToSlash(p)
	rows, err := d.db.Query(`SELECT id, path FROM folders`)
	if err != nil {
		return 0
	}
	type folder struct {
		id   int64
		path string
	}
	var fs []folder
	for rows.Next() {
		var f folder
		rows.Scan(&f.id, &f.path)
		fs = append(fs, f)
	}
	rows.Close()
	for _, f := range fs {
		if rel, ok := strings.CutPrefix(p, strings.TrimSuffix(f.path, "/")+"/"); ok {
			var id int64
			d.db.QueryRow(`SELECT id FROM tracks WHERE folder_id = ? AND relpath = ?`, f.id, rel).Scan(&id)
			return id
		}
	}
	return 0
}

func (d *Daemon) getState(key string, v *string) {
	d.db.QueryRow(`SELECT value FROM state WHERE key = ?`, key).Scan(v)
}

func (d *Daemon) setState(key, v string) {
	d.db.Exec(`INSERT INTO state(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, v)
}
