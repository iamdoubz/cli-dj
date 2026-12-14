package main

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ---- smart playlists: a rule (field=value opts) instead of stored tracks ----

var smartText = map[string]string{"genre": "t.genre", "artist": "t.artist", "album": "t.album", "title": "t.title"}
var smartRange = map[string]string{"bpm": "t.bpm", "lufs": "t.lufs", "duration": "t.duration",
	"plays": "(SELECT count(*) FROM history h WHERE h.track_id = t.id AND h.skipped = 0)"}

// smartWhere turns a rule into parameterized SQL over tracks t. Values never reach the SQL text:
// the socket is reachable from other containers.
func smartWhere(rule map[string]string) (string, []any, error) {
	var where []string
	var args []any
	keys := make([]string, 0, len(rule))
	for k := range rule {
		keys = append(keys, k)
	}
	slices.Sort(keys) // stable SQL for the same rule
	for _, k := range keys {
		v := rule[k]
		switch {
		case smartText[k] != "": // genre=house,techno: contains any (case-insensitive)
			var or []string
			for _, w := range strings.Split(v, ",") {
				or = append(or, smartText[k]+` LIKE ? ESCAPE '\'`)
				args = append(args, "%"+strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.TrimSpace(w))+"%")
			}
			where = append(where, "("+strings.Join(or, " OR ")+")")
		case smartRange[k] != "": // bpm=118..124, lufs=-16.., plays=..3, bpm=128
			lo, hi, ok := strings.Cut(v, "..")
			if !ok {
				hi = lo
			}
			for _, b := range []struct{ s, op string }{{lo, ">="}, {hi, "<="}} {
				if b.s == "" {
					continue
				}
				f, err := strconv.ParseFloat(b.s, 64)
				if err != nil {
					return "", nil, fmt.Errorf("%s=%s: want a number or a range like 118..124", k, v)
				}
				where = append(where, smartRange[k]+" "+b.op+" ?")
				args = append(args, f)
			}
		case k == "key": // key=8A,Am,F#m: Camelot or note names, matched in every spelling
			var sp []any
			for _, w := range strings.Split(v, ",") {
				n, ok := camelot(w)
				if !ok {
					return "", nil, fmt.Errorf("key=%s: %q is not a key (8A, 11B, Am, F#m, Eb)", v, w)
				}
				sp = append(sp, keySpellings(n)...)
			}
			where = append(where, "t.key IN (?"+strings.Repeat(",?", len(sp)-1)+")")
			args = append(args, sp...)
		case k == "notplayed": // notplayed=3d or 12h: not started in that time
			n, err := strconv.Atoi(strings.TrimRight(v, "dh"))
			if err != nil || !strings.HasSuffix(v, "d") && !strings.HasSuffix(v, "h") {
				return "", nil, fmt.Errorf("notplayed=%s: want days or hours, like 3d or 12h", v)
			}
			ago := time.Duration(n) * time.Hour
			if strings.HasSuffix(v, "d") {
				ago *= 24
			}
			where = append(where, "NOT EXISTS (SELECT 1 FROM history h WHERE h.track_id = t.id AND h.started_at >= ?)")
			args = append(args, time.Now().Add(-ago).UTC().Format(time.RFC3339))
		default:
			return "", nil, fmt.Errorf("unknown rule field %q (genre artist album title bpm lufs duration plays key notplayed)", k)
		}
	}
	if len(where) == 0 {
		return "", nil, fmt.Errorf("a smart playlist needs at least one rule, e.g. genre=house bpm=118..124")
	}
	return strings.Join(where, " AND "), args, nil
}

func smartQuery(ruleJSON string) (string, []any, error) {
	var rule map[string]string
	if err := json.Unmarshal([]byte(ruleJSON), &rule); err != nil {
		return "", nil, err
	}
	w, args, err := smartWhere(rule)
	return `SELECT t.id FROM tracks t JOIN folders f ON f.id = t.folder_id WHERE t.missing = 0 AND ` + w +
		` ORDER BY f.path, t.relpath`, args, err
}

// ---- keys ----

// camelot maps a key to its Camelot number: 1..12 minor (A), 13..24 major (B). Takes Camelot ("8A"),
// and note names as Mixxx and the analyzer write them ("Am", "F#m", "Eb", "B♭m").
func camelot(s string) (int, bool) {
	s = strings.NewReplacer("♯", "#", "♭", "b", " ", "").Replace(s)
	if s == "" {
		return 0, false
	}
	if n, err := strconv.Atoi(s[:len(s)-1]); err == nil {
		switch {
		case n < 1 || n > 12:
		case s[len(s)-1] == 'A' || s[len(s)-1] == 'a':
			return n, true
		case s[len(s)-1] == 'B' || s[len(s)-1] == 'b':
			return n + 12, true
		}
		return 0, false
	}
	pc := strings.Index("C D EF G A B", strings.ToUpper(s[:1]))
	if pc < 0 {
		return 0, false
	}
	rest := s[1:]
	if strings.HasPrefix(rest, "#") {
		pc, rest = pc+1, rest[1:]
	} else if strings.HasPrefix(rest, "b") {
		pc, rest = pc+11, rest[1:]
	}
	minor := rest == "m" || rest == "min" || rest == "minor"
	if !minor && rest != "" && rest != "maj" && rest != "major" {
		return 0, false
	}
	off, add := 8, 12
	if minor {
		off, add = 5, 0
	}
	n := (pc%12*7 + off) % 12
	if n == 0 {
		n = 12
	}
	return n + add, true
}

// keySpellings lists the ways a key can be written in the tracks table, for key IN (...).
func keySpellings(n int) []any {
	out := []any{strconv.Itoa((n-1)%12+1) + map[bool]string{true: "A", false: "B"}[n <= 12]}
	for _, note := range []string{"C", "C#", "Db", "D", "D#", "Eb", "E", "F", "F#", "Gb", "G", "G#", "Ab", "A", "A#", "Bb", "B"} {
		for _, m := range []string{"", "m"} {
			if k, _ := camelot(note + m); k == n {
				out = append(out, note+m, strings.NewReplacer("#", "♯", "b", "♭").Replace(note)+m)
			}
		}
	}
	return out
}

// keyDist: steps around the Camelot wheel, +1 for switching minor/major. 0 = same key,
// 1 = neighbour or relative key (the usual harmonic mixes).
func keyDist(a, b int) int {
	d := (a - b + 24) % 12
	d = min(d, 12-d)
	if (a <= 12) != (b <= 12) {
		d++
	}
	return d
}

// ---- mix mode: order a context so each track follows a harmonic neighbour at a close tempo ----

type mixInfo struct {
	bpm float64
	key int // 0 = unknown
}

// mixCost of playing b after a. ponytail: weights are a guess (one Camelot step ≈ 4 % tempo);
// tune them after listening.
func mixCost(a, b mixInfo) float64 {
	k := 3.0 // unknown key: neutral-ish
	if a.key != 0 && b.key != 0 {
		k = float64(keyDist(a.key, b.key))
	}
	t := 8.0                    // unknown tempo
	if a.bpm > 0 && b.bpm > 0 { // half/double time counts as close, as in the beatmatch (engine.liq)
		lo, hi := min(a.bpm, b.bpm), max(a.bpm, b.bpm)
		t = min(hi/lo-1, math.Abs(hi/2-lo)/min(hi/2, lo)) * 100
	}
	return 4*k + t
}

// mixOrder chains ids greedily, cheapest next track first. ids should already be shuffled: the chain
// runs within windows of mixWindow tracks, carrying the last track over, so it stays O(n·window)
// on a whole library. ponytail: a window can end on a poor match; a global path (TSP-ish) if that matters.
const mixWindow = 200

func mixOrder(ids []int64, info map[int64]mixInfo) []int64 {
	out := make([]int64, 0, len(ids))
	for start := 0; start < len(ids); start += mixWindow {
		win := slices.Clone(ids[start:min(start+mixWindow, len(ids))])
		if len(out) == 0 { // begin with a track that has both tempo and key, if the window has one
			if i := slices.IndexFunc(win, func(id int64) bool { return info[id].bpm > 0 && info[id].key != 0 }); i > 0 {
				win[0], win[i] = win[i], win[0]
			}
			out, win = append(out, win[0]), win[1:]
		}
		for len(win) > 0 {
			cur, best := info[out[len(out)-1]], 0
			for i := 1; i < len(win); i++ {
				if mixCost(cur, info[win[i]]) < mixCost(cur, info[win[best]]) {
					best = i
				}
			}
			out = append(out, win[best])
			win = slices.Delete(win, best, best+1)
		}
	}
	return out
}

// mixInfos loads tempo and key for ids in one query (json_each: no limit on the number of ids).
func (d *Daemon) mixInfos(ids []int64) (map[int64]mixInfo, error) {
	b, _ := json.Marshal(ids)
	rows, err := d.db.Query(`SELECT t.id, coalesce(t.bpm, 0), coalesce(t.key, '') FROM json_each(?) j JOIN tracks t ON t.id = j.value`, string(b))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]mixInfo{}
	for rows.Next() {
		var id int64
		var m mixInfo
		var k string
		rows.Scan(&id, &m.bpm, &k)
		m.key, _ = camelot(k)
		out[id] = m
	}
	return out, rows.Err()
}
