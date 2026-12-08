package main

import (
	"regexp"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

var ansi = regexp.MustCompile("\x1b" + `\[[0-9;]*m`)

func TestTUIRender(t *testing.T) {
	if got := ansi.ReplaceAllString(fit(bold+"abcdef"+reset+"gh", 4), ""); got != "abcd" {
		t.Fatalf("fit: %q", got)
	}
	if rowID("2. [queue] 42: A - B") != "42" || rowID("7: A - B (C)") != "7" {
		t.Fatal("rowID")
	}
	m := &tui{mode: "main", w: 100, h: 30}
	st := tuiStatus{Stream: "stream.mp3: up", Repeat: "all", EQ: []float64{-2, 0, 1}, Duck: 0.25, Next: "8: X - Y"}
	st.Playing = &struct {
		ID                   int64
		Artist, Title, Album string
		Position, Duration   float64
	}{1, "Daft Punk", "One More Time", "Discovery", 60, 320}
	m.Update(dataMsg{st: st, queue: []string{"1. [queue] 8: X - Y", "2. [context] 9: Z - W"}})
	screen := ansi.ReplaceAllString(m.View().Content, "")
	for _, want := range []string{"ON AIR", "Daft Punk - One More Time", "1:00 / 5:20", "low -2", "> 1. [queue] 8: X - Y"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("screen lacks %q:\n%s", want, screen)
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
