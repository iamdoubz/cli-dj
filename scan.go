package main

import (
	"database/sql"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dhowden/tag"
)

var audioExt = map[string]bool{".mp3": true, ".flac": true, ".wav": true, ".m4a": true, ".aac": true, ".opus": true, ".ogg": true}

type ScanResult struct {
	Folder                         string
	Files, Added, Changed, Missing int
	Took                           string
}

// scanProgress is what `clidj status` shows under "scan": the running scan, else the last one.
type scanProgress struct {
	mu     sync.Mutex
	cur    ScanResult // running scan; Folder is "" when idle
	expect int        // tracks present after the previous scan, for a rough percentage
	start  time.Time
	last   string
}

func (p *scanProgress) set(r ScanResult) { p.mu.Lock(); p.cur = r; p.mu.Unlock() }

func (p *scanProgress) String() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	r := p.cur
	if r.Folder == "" {
		return p.last
	}
	s := fmt.Sprintf("scanning %s: %d files", r.Folder, r.Files)
	if p.expect > 0 {
		s = fmt.Sprintf("scanning %s: %d of ~%d files (%d%%)", r.Folder, r.Files, p.expect, min(99, r.Files*100/p.expect))
	}
	return fmt.Sprintf("%s, %d added, %d changed, %s", s, r.Added, r.Changed, time.Since(p.start).Round(time.Second))
}

// scanFolder walks one music folder and syncs it into the DB. Only new or changed files (by size and
// mtime) get their tags read. NAS safety: if the root is unreadable or holds no audio files at all,
// abort without touching anything, so a dropped mount never marks the library missing.
func (d *Daemon) scanFolder(root string) (*ScanResult, error) {
	start := time.Now()
	root = strings.TrimSuffix(filepath.ToSlash(root), "/")
	if _, err := os.ReadDir(root); err != nil {
		return nil, fmt.Errorf("scan %s aborted: %v", root, err)
	}
	var fid int64
	if err := d.db.QueryRow(`INSERT INTO folders(path) VALUES (?) ON CONFLICT(path) DO UPDATE SET path = path RETURNING id`, root).Scan(&fid); err != nil {
		return nil, err
	}
	r := &ScanResult{Folder: root}
	var expect int
	d.db.QueryRow(`SELECT count(*) FROM tracks WHERE folder_id = ? AND missing = 0`, fid).Scan(&expect)
	sp := &d.scanP
	sp.mu.Lock()
	sp.cur, sp.start, sp.expect = *r, start, expect
	sp.mu.Unlock()
	defer func() { // runs after r is final; failed scans keep the previous "last"
		sp.mu.Lock()
		if r.Took != "" {
			sp.last = fmt.Sprintf("last scan %s: %d files, %d added, %d changed, %d missing (%s, finished %s)",
				root, r.Files, r.Added, r.Changed, r.Missing, r.Took, time.Now().Format("Jan 2 15:04"))
		}
		sp.cur = ScanResult{}
		sp.mu.Unlock()
	}()
	var seen []int64
	tx, err := d.db.Begin()
	if err != nil {
		return nil, err
	}
	lastCommit := time.Now()
	commitEvery := func() error { // short write transactions: playback events must never wait on a slow NAS scan
		if time.Since(lastCommit) < 500*time.Millisecond {
			return nil
		}
		lastCommit = time.Now()
		if err := tx.Commit(); err != nil {
			return err
		}
		tx, err = d.db.Begin()
		return err
	}
	walkErr := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			log.Printf("scan: %v", err) // unreadable subfolder: skip it, keep going
			if e != nil && e.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if e.IsDir() || !audioExt[strings.ToLower(filepath.Ext(p))] {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return nil
		}
		r.Files++
		rel := strings.TrimPrefix(filepath.ToSlash(p), root+"/")
		var id, size, mtime, missing int64
		err = tx.QueryRow(`SELECT id, size, mtime, missing FROM tracks WHERE folder_id = ? AND relpath = ?`, fid, rel).Scan(&id, &size, &mtime, &missing)
		switch {
		case err == sql.ErrNoRows:
			t := readTags(p)
			err = tx.QueryRow(`INSERT INTO tracks(folder_id, relpath, size, mtime, title, artist, album, genre) VALUES (?,?,?,?,?,?,?,?) RETURNING id`,
				fid, rel, info.Size(), info.ModTime().Unix(), t[0], t[1], t[2], t[3]).Scan(&id)
			r.Added++
		case err != nil:
			return err
		case size != info.Size() || mtime != info.ModTime().Unix():
			t := readTags(p) // changed file: re-read tags, drop analysis made from the old audio
			_, err = tx.Exec(`UPDATE tracks SET size=?, mtime=?, missing=0, title=?, artist=?, album=?, genre=?, duration=NULL,
				bpm=NULL, key=NULL, lufs=NULL, cue_in=NULL, cue_out=NULL, intro_bpm=NULL, intro_beat=NULL, outro_bpm=NULL,
				outro_beat=NULL, analysis_src=NULL, analyzed=NULL WHERE id=?`,
				info.Size(), info.ModTime().Unix(), t[0], t[1], t[2], t[3], id)
			r.Changed++
		case missing != 0:
			_, err = tx.Exec(`UPDATE tracks SET missing = 0 WHERE id = ?`, id)
		}
		if err != nil {
			return err
		}
		seen = append(seen, id)
		sp.set(*r)
		return commitEvery()
	})
	if walkErr != nil {
		tx.Rollback()
		return nil, walkErr
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if r.Files == 0 {
		return nil, fmt.Errorf("scan %s aborted: no audio files found (mount down?); nothing marked missing", root)
	}
	// Mark tracks we didn't see as missing. Only the ids of present tracks are held in memory (8 bytes each).
	slices.Sort(seen)
	rows, err := d.db.Query(`SELECT id FROM tracks WHERE folder_id = ? AND missing = 0`, fid)
	if err != nil {
		return nil, err
	}
	var gone []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		if _, ok := slices.BinarySearch(seen, id); !ok {
			gone = append(gone, id)
		}
	}
	rows.Close()
	for _, id := range gone {
		d.db.Exec(`UPDATE tracks SET missing = 1 WHERE id = ?`, id)
	}
	r.Missing = len(gone)
	r.Took = time.Since(start).Round(time.Millisecond).String()
	log.Printf("scan %s: %d files, %d added, %d changed, %d missing (%s)", root, r.Files, r.Added, r.Changed, r.Missing, r.Took)
	return r, nil
}

// readTags returns title, artist, album, genre. Title falls back to the file name.
func readTags(p string) [4]string {
	t := [4]string{strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))}
	f, err := os.Open(p)
	if err != nil {
		return t
	}
	defer f.Close()
	m, err := tag.ReadFrom(f)
	if err != nil {
		return t
	}
	if m.Title() != "" {
		t[0] = m.Title()
	}
	t[1], t[2], t[3] = m.Artist(), m.Album(), m.Genre()
	return t
}

// coverArt returns the track's cover image: its embedded picture, else cover.* or folder.*
// (jpg/jpeg/png, any case) in its folder. nil if none.
// ponytail: read on each track start, not stored in the db; covers stay with the music.
func coverArt(p string) []byte {
	if f, err := os.Open(p); err == nil {
		m, err := tag.ReadFrom(f)
		f.Close()
		if err == nil && m.Picture() != nil && len(m.Picture().Data) > 0 {
			return m.Picture().Data
		}
	}
	dir := filepath.Dir(p)
	ents, _ := os.ReadDir(dir)
	for _, want := range []string{"cover", "folder"} {
		for _, e := range ents {
			n := strings.ToLower(e.Name())
			ext := filepath.Ext(n)
			if strings.TrimSuffix(n, ext) == want && (ext == ".jpg" || ext == ".jpeg" || ext == ".png") {
				if b, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil {
					return b
				}
			}
		}
	}
	return nil
}

// scanSchedule runs each folder's scans: startup and interval folders at startup, interval ones again
// every interval. Manual folders only scan on `clidj scan`.
func (d *Daemon) scanSchedule() {
	for _, f := range d.cfg.Folders {
		if f.Scan == "manual" {
			continue
		}
		go func() {
			for {
				d.scanMu.Lock()
				if _, err := d.scanFolder(f.Path); err != nil {
					log.Printf("scan %s: %v", f.Path, err)
				}
				d.scanMu.Unlock()
				if f.Scan != "interval" {
					return
				}
				iv, _ := time.ParseDuration(f.Interval)
				time.Sleep(iv)
			}
		}()
	}
}
