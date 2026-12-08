package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

// The TUI is just another socket client: it polls `status` and `queue.list` once a second and sends
// the same commands as the CLI.

const (
	bold  = "\x1b[1m"
	dim   = "\x1b[2m"
	rev   = "\x1b[7m"
	green = "\x1b[32m"
	red   = "\x1b[31m"
	reset = "\x1b[0m"
)

type tuiStatus struct {
	Playing *struct {
		ID                   int64
		Artist, Title, Album string
		Position, Duration   float64
	}
	Next, Stream, Repeat, Context string
	Queue                         int
	EQ                            []float64
	Duck                          float64
}

type tui struct {
	sock    string
	st      tuiStatus
	queue   []string
	mode    string // main | search | playlists | history | eq | help
	typing  bool   // typing a search query
	input   string
	list    []string // rows of the current list (queue in main mode)
	cur     int
	band    int // EQ band being edited
	flash   string
	err     string
	w, h    int
	shuffle bool // for play.playlist
}

type tickMsg struct{}
type dataMsg struct {
	st    tuiStatus
	queue []string
	err   error
}
type listMsg struct {
	mode string
	list []string
	err  error
}
type doneMsg struct {
	text string
	err  error
}

func runTUI(sock string) error {
	_, err := tea.NewProgram(&tui{sock: sock, mode: "main"}).Run()
	return err
}

func (m *tui) Init() tea.Cmd { return m.poll() }

func (m *tui) poll() tea.Cmd {
	return func() tea.Msg {
		var d dataMsg
		raw, err := call(m.sock, Req{Cmd: "status"})
		if err != nil {
			return dataMsg{err: err}
		}
		json.Unmarshal(raw, &d.st)
		if raw, err = call(m.sock, Req{Cmd: "queue.list"}); err == nil {
			json.Unmarshal(raw, &d.queue)
		}
		return d
	}
}

// send runs a command and reports its result in the footer.
func (m *tui) send(cmd string, args ...string) tea.Cmd {
	return func() tea.Msg {
		raw, err := call(m.sock, Req{Cmd: cmd, Args: args})
		var s string
		if json.Unmarshal(raw, &s) != nil {
			s = cmd + ": ok"
		}
		return doneMsg{s, err}
	}
}

func (m *tui) send2(r Req) tea.Cmd {
	return func() tea.Msg {
		_, err := call(m.sock, r)
		return doneMsg{r.Cmd + ": ok", err}
	}
}

func (m *tui) fetchList(mode, cmd string, args ...string) tea.Cmd {
	return func() tea.Msg {
		r := Req{Cmd: cmd, Args: args}
		if mode == "history" {
			r.Opts = map[string]string{"since": time.Now().Add(-7 * 24 * time.Hour).UTC().Format(time.RFC3339)}
		}
		raw, err := call(m.sock, r)
		var l []string
		json.Unmarshal(raw, &l)
		return listMsg{mode, l, err}
	}
}

// rowID pulls the track id out of a list row ("1. [queue] 42: ..." or "42: ...").
func rowID(row string) string {
	if i := strings.Index(row, "] "); i >= 0 {
		row = row[i+2:]
	}
	id, _, _ := strings.Cut(row, ":")
	return strings.TrimSpace(id)
}

func (m *tui) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
	case tickMsg:
		return m, m.poll()
	case dataMsg:
		m.err = ""
		if msg.err != nil {
			m.err = msg.err.Error()
		} else {
			m.st, m.queue = msg.st, msg.queue
			if m.mode == "main" || m.mode == "eq" {
				m.list = m.queue
			}
		}
		m.cur = min(m.cur, max(0, len(m.list)-1))
		return m, tea.Tick(time.Second, func(time.Time) tea.Msg { return tickMsg{} })
	case listMsg:
		if msg.err != nil {
			m.flash = red + msg.err.Error() + reset
		} else if m.mode == msg.mode {
			m.list, m.cur = msg.list, 0
			if len(m.list) == 0 {
				m.flash = "nothing found"
			}
		}
	case doneMsg:
		m.flash = msg.text
		if msg.err != nil {
			m.flash = red + msg.err.Error() + reset
		}
		return m, m.poll()
	case tea.KeyPressMsg:
		return m.key(msg)
	}
	return m, nil
}

func (m *tui) key(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := k.String()
	if m.typing {
		switch key {
		case "enter":
			m.typing = false
			return m, m.fetchList("search", "library.search", m.input)
		case "esc":
			m.typing = false
		case "backspace":
			if r := []rune(m.input); len(r) > 0 {
				m.input = string(r[:len(r)-1])
			}
		case "space":
			m.input += " "
		default:
			m.input += k.Text
		}
		return m, nil
	}
	sel := ""
	if m.cur < len(m.list) {
		sel = m.list[m.cur]
	}
	switch key {
	case "ctrl+c", "q":
		return m, tea.Quit
	case "up", "k":
		if m.mode == "eq" {
			return m, m.eq(+1)
		}
		m.cur = max(0, m.cur-1)
	case "down", "j":
		if m.mode == "eq" {
			return m, m.eq(-1)
		}
		m.cur = min(max(0, len(m.list)-1), m.cur+1)
	case "left", "right":
		if m.mode == "eq" {
			m.band = (m.band + map[string]int{"left": 2, "right": 1}[key]) % 3
		}
	case "esc":
		m.mode, m.list, m.cur, m.flash = "main", m.queue, 0, ""
	case "?":
		m.mode = "help"
	case "/":
		m.mode, m.typing, m.input, m.list, m.cur = "search", true, "", nil, 0
	case "p":
		m.mode, m.list, m.cur = "playlists", nil, 0
		return m, m.fetchList("playlists", "playlist.list")
	case "h":
		m.mode, m.list, m.cur = "history", nil, 0
		return m, m.fetchList("history", "history")
	case "e":
		m.mode, m.list = "eq", m.queue
	case "s":
		return m, m.send("skip")
	case "r":
		next := map[string]string{"off": "all", "all": "one", "one": "off"}[m.st.Repeat]
		return m, m.send("repeat", next)
	case "t":
		if strings.Contains(m.st.Stream, ": up") || strings.Contains(m.st.Stream, "retry") {
			return m, m.send("stream.stop")
		}
		return m, m.send("stream.start")
	case "[", "]":
		d := map[string]float64{"[": -0.05, "]": 0.05}[key]
		v := min(1, max(0, m.st.Duck+d))
		return m, m.send("voice.duck", fmt.Sprintf("%.2f", v))
	case "S":
		m.shuffle = !m.shuffle
		m.flash = fmt.Sprintf("play playlists with shuffle: %v", m.shuffle)
	case "enter":
		switch m.mode {
		case "main", "search":
			if id := rowID(sel); id != "" {
				return m, m.send("next.set", id)
			}
		case "playlists":
			name := sel
			if i := strings.LastIndex(sel, " ("); i > 0 {
				name = sel[:i]
			}
			r := Req{Cmd: "play.playlist", Args: []string{name}}
			if m.shuffle {
				r.Opts = map[string]string{"shuffle": "on"}
			}
			return m, m.send2(r)
		}
	case "a":
		if m.mode == "search" && rowID(sel) != "" {
			return m, m.send("queue.add", rowID(sel))
		}
	case "x", "delete":
		if m.mode == "main" && strings.Contains(sel, "[queue]") {
			pos, _, _ := strings.Cut(sel, ".")
			return m, m.send("queue.remove", pos)
		}
	case "0":
		if m.mode == "eq" {
			eq := append([]float64{0, 0, 0}, m.st.EQ...)[len(m.st.EQ):]
			eq[m.band] = 0
			return m, m.send2(eqReq(eq))
		}
	}
	return m, nil
}

func eqReq(eq []float64) Req {
	return Req{Cmd: "eq.set", Opts: map[string]string{
		"low": fmt.Sprintf("%g", eq[0]), "mid": fmt.Sprintf("%g", eq[1]), "high": fmt.Sprintf("%g", eq[2])}}
}

func (m *tui) eq(step float64) tea.Cmd {
	if len(m.st.EQ) != 3 {
		return nil
	}
	eq := append([]float64(nil), m.st.EQ...)
	eq[m.band] = min(12, max(-40, eq[m.band]+step))
	return m.send2(eqReq(eq))
}

func clock(s float64) string { return fmt.Sprintf("%d:%02d", int(s)/60, int(s)%60) }

func (m *tui) View() tea.View {
	w := max(m.w, 40)
	var b strings.Builder
	line := func(s string) { b.WriteString(fit(s, w) + "\n") }

	onAir := red + "● OFF AIR" + reset
	if strings.Contains(m.st.Stream, ": up") {
		onAir = green + "● ON AIR" + reset
	}
	line(bold + "clidj" + reset + "  " + onAir + "  " + dim + m.st.Stream + reset)
	if m.err != "" {
		line(red + m.err + reset)
	}
	line("")
	if p := m.st.Playing; p != nil {
		name := p.Title
		if p.Artist != "" {
			name = p.Artist + " - " + p.Title
		}
		line(bold + "▶ " + name + reset + dim + "  " + p.Album + reset)
		bar := 30
		done := 0
		if p.Duration > 0 {
			done = min(bar, int(float64(bar)*p.Position/p.Duration))
		}
		line("  " + strings.Repeat("█", done) + dim + strings.Repeat("░", bar-done) + reset + "  " + clock(p.Position) + " / " + clock(p.Duration))
	} else {
		line(dim + "  nothing playing" + reset)
	}
	if m.st.Next != "" {
		line(dim + "  next: " + reset + m.st.Next)
	}
	ctx := m.st.Context
	if ctx == "" {
		ctx = "no playlist/folder"
	}
	eq := ""
	for i, n := range []string{"low", "mid", "high"} {
		v := ""
		if i < len(m.st.EQ) {
			v = fmt.Sprintf("%s %+g", n, m.st.EQ[i])
		}
		if m.mode == "eq" && i == m.band {
			v = rev + v + reset
		}
		eq += v + " "
	}
	line(dim + fmt.Sprintf("  repeat %s · %s · ", m.st.Repeat, ctx) + reset + "EQ " + eq + dim + fmt.Sprintf("· duck %.2f", m.st.Duck) + reset)
	line("")

	title := map[string]string{"main": "Up next", "eq": "Up next", "search": "Search", "playlists": "Playlists", "history": "History (7 days)", "help": "Keys"}[m.mode]
	line(bold + "── " + title + " " + strings.Repeat("─", max(0, w-len(title)-5)) + reset)
	if m.mode == "search" {
		cursor := ""
		if m.typing {
			cursor = "▏"
		}
		line("  search: " + m.input + cursor)
	}
	rows := max(3, m.h-14)
	if m.mode == "help" {
		for _, l := range strings.Split(helpText, "\n") {
			line("  " + l)
		}
	} else {
		start := max(0, min(m.cur-rows/2, len(m.list)-rows))
		for i := start; i < len(m.list) && i < start+rows; i++ {
			if i == m.cur && m.mode != "history" {
				line(rev + "> " + m.list[i] + reset)
			} else {
				line("  " + m.list[i])
			}
		}
		if len(m.list) == 0 && m.mode != "search" {
			line(dim + "  (empty)" + reset)
		}
	}
	for strings.Count(b.String(), "\n") < max(0, m.h-2) {
		b.WriteString("\n")
	}
	if m.flash != "" {
		line(m.flash)
	} else {
		line(dim + footer[m.mode] + reset)
	}
	v := tea.NewView(b.String())
	v.AltScreen = true
	return v
}

// fit cuts s to w visible runes; ANSI escape sequences pass through and don't count.
func fit(s string, w int) string {
	var out strings.Builder
	n, esc := 0, false
	for _, r := range s {
		if r == 0x1b {
			esc = true
		}
		if esc {
			out.WriteRune(r)
			esc = r != 'm'
			continue
		}
		if n < w {
			out.WriteRune(r)
			n++
		}
	}
	return out.String() + reset
}

var footer = map[string]string{
	"main":      "s skip · enter play next · x remove · / search · p playlists · h history · e EQ · r repeat · t on/off air · [ ] duck · ? help · q quit",
	"eq":        "←→ band · ↑↓ ±1 dB · 0 reset band · esc done",
	"search":    "type, enter to search · ↑↓ select · enter play next · a add to queue · / new search · esc back",
	"playlists": "enter play playlist · S toggle shuffle · esc back",
	"history":   "esc back",
	"help":      "esc back",
}

const helpText = `s        skip to the next track (crossfade)
enter    play the selected track next
x        remove the selected track from the queue
/        search the library; then a = add to queue, enter = play next
p        playlists; enter plays one (S toggles shuffle)
h        what played in the last 7 days
e        master EQ: left/right picks a band, up/down changes it by 1 dB
r        repeat: off -> all -> one
t        go on air / off air (connect / disconnect Icecast)
[ ]      music level while you talk on the voice input (duck)
q        quit (the stream keeps going: it's the daemon that plays)`
