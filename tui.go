package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"strconv"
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
	Next, Stream, Repeat, Context, Scan, Transition string
	Queue, Library                                  int
	EQ                                              []float64
	Duck                                            float64
}

type tui struct {
	sock    string
	st      tuiStatus
	queue   []string
	mode    string // main | search | playlists | playlist | history | eq | help
	typing  bool   // typing a search query, or a new playlist's name in playlists mode
	pl      string // the playlist last opened: shown in playlist mode, target of + in search
	input   string
	list    []string // rows of the current list (queue in main mode)
	cur     int
	band    int // EQ band being edited
	flash   string
	err     string
	w, h    int
	shuffle bool     // for play.playlist
	mix     bool     // for play.playlist and L: order by key and tempo
	artID   int64    // track whose cover is in art
	art     []string // cover drawn as artRows lines, top right; nil if none
}

const artRows = 7 // cover height in lines (2*artRows cells wide); the header is at least this tall while playing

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
type artMsg struct {
	id   int64
	rows []string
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

// fetchArt gets a track's cover from the daemon and draws it; no cover or not an image: no rows.
func (m *tui) fetchArt(id int64) tea.Cmd {
	return func() tea.Msg {
		raw, err := call(m.sock, Req{Cmd: "track.art", Args: []string{strconv.FormatInt(id, 10)}})
		var b []byte
		if err != nil || json.Unmarshal(raw, &b) != nil {
			return artMsg{id: id}
		}
		img, _, err := image.Decode(bytes.NewReader(b))
		if err != nil {
			return artMsg{id: id}
		}
		return artMsg{id, halfBlocks(img, artRows)}
	}
}

// halfBlocks draws img in rows lines of 2*rows cells. Each cell is ▀: the top pixel is its 24-bit
// foreground, the bottom one its background, so a square cover stays square. Pixels are box averages.
func halfBlocks(img image.Image, rows int) []string {
	n := 2 * rows
	sum := make([][4]uint64, n*n) // r, g, b, count
	bd := img.Bounds()
	for y := bd.Min.Y; y < bd.Max.Y; y++ {
		for x := bd.Min.X; x < bd.Max.X; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			p := &sum[(y-bd.Min.Y)*n/bd.Dy()*n+(x-bd.Min.X)*n/bd.Dx()]
			p[0], p[1], p[2], p[3] = p[0]+uint64(r>>8), p[1]+uint64(g>>8), p[2]+uint64(b>>8), p[3]+1
		}
	}
	px := func(i int) (uint64, uint64, uint64) {
		c := max(sum[i][3], 1) // a cover under n pixels leaves gaps: black
		return sum[i][0] / c, sum[i][1] / c, sum[i][2] / c
	}
	out := make([]string, rows)
	for r := range rows {
		var s strings.Builder
		for c := range n {
			tr, tg, tb := px(2*r*n + c)
			br, bg, bb := px((2*r+1)*n + c)
			fmt.Fprintf(&s, "\x1b[38;2;%d;%d;%dm\x1b[48;2;%d;%d;%dm▀", tr, tg, tb, br, bg, bb)
		}
		out[r] = s.String() + reset
	}
	return out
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

// rowID pulls the track id out of a list row ("1. [queued] 42: ..." or "42: ...").
func rowID(row string) string {
	if i := strings.Index(row, "] "); i >= 0 {
		row = row[i+2:]
	}
	id, _, _ := strings.Cut(row, ":")
	if i := strings.LastIndex(id, ". "); i >= 0 { // playlist row "3. 42: ..."
		id = id[i+2:]
	}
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
		tick := tea.Tick(time.Second, func(time.Time) tea.Msg { return tickMsg{} })
		var id int64
		if m.st.Playing != nil && msg.err == nil {
			id = m.st.Playing.ID
		}
		if id != m.artID { // a new track (or none): fetch its cover once
			m.artID, m.art = id, nil
			if id != 0 {
				return m, tea.Batch(tick, m.fetchArt(id))
			}
		}
		return m, tick
	case artMsg:
		if msg.id == m.artID {
			m.art = msg.rows
		}
	case listMsg:
		if msg.err != nil {
			m.flash = red + msg.err.Error() + reset
		} else if m.mode == msg.mode {
			m.list = msg.list // keys that switch lists reset cur; a refresh keeps it
			m.cur = min(m.cur, max(0, len(m.list)-1))
			if len(m.list) == 0 && m.mode != "playlist" {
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
			if m.mode == "playlists" {
				return m, tea.Sequence(m.send("playlist.create", m.input), m.fetchList("playlists", "playlist.list"))
			}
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
		if m.mode == "playlist" {
			return m.key(tea.KeyPressMsg{Code: 'p', Text: "p"})
		}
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
	case "b":
		return m, m.send("transition", "toggle")
	case "[", "]":
		d := map[string]float64{"[": -0.05, "]": 0.05}[key]
		v := min(1, max(0, m.st.Duck+d))
		return m, m.send("voice.duck", fmt.Sprintf("%.2f", v))
	case "L":
		return m, m.send2(Req{Cmd: "play.library", Opts: map[string]string{"shuffle": "on", "mix": fmt.Sprint(m.mix)}})
	case "S":
		m.shuffle = !m.shuffle
		m.flash = fmt.Sprintf("play playlists with shuffle: %v", m.shuffle)
	case "M":
		m.mix = !m.mix
		m.flash = fmt.Sprintf("mix (order by key and tempo) for P and L: %v", m.mix)
	case "enter":
		switch m.mode {
		case "main", "search":
			if id := rowID(sel); id != "" {
				return m, m.send("next.set", id)
			}
		case "playlist":
			if id := rowID(sel); id != "" {
				return m, m.send("next.set", id)
			}
		case "playlists":
			if sel != "" {
				m.mode, m.pl, m.list, m.cur = "playlist", playlistName(sel), nil, 0
				return m, m.fetchList("playlist", "playlist.show", m.pl)
			}
		}
	case "P":
		name := m.pl
		if m.mode == "playlists" {
			name = playlistName(sel)
		}
		if (m.mode == "playlists" || m.mode == "playlist") && name != "" {
			r := Req{Cmd: "play.playlist", Args: []string{name}, Opts: map[string]string{"shuffle": fmt.Sprint(m.shuffle), "mix": fmt.Sprint(m.mix)}}
			return m, m.send2(r)
		}
	case "n":
		if m.mode == "playlists" {
			m.typing, m.input = true, ""
		}
	case "a":
		if m.mode == "search" && rowID(sel) != "" {
			return m, m.send("queue.add", rowID(sel))
		}
	case "+":
		if m.mode == "search" && rowID(sel) != "" {
			if m.pl == "" {
				m.flash = "open a playlist first (p, then enter): + adds to the playlist you opened last"
				return m, nil
			}
			return m, m.send("playlist.add", m.pl, rowID(sel))
		}
	case "x", "delete":
		if m.mode == "main" && strings.Contains(sel, "[queued]") {
			pos, _, _ := strings.Cut(sel, ".")
			return m, m.send("queue.remove", pos)
		}
		if m.mode == "playlist" && sel != "" {
			pos, _, _ := strings.Cut(sel, ".")
			return m, tea.Sequence(m.send("playlist.remove", m.pl, pos), m.fetchList("playlist", "playlist.show", m.pl))
		}
	case "K", "shift+up", "J", "shift+down":
		to := m.cur + map[bool]int{true: -1, false: 1}[key == "K" || key == "shift+up"]
		if m.mode != "playlist" || to < 0 || to >= len(m.list) {
			return m, nil
		}
		from, _, _ := strings.Cut(sel, ".")
		dest, _, _ := strings.Cut(m.list[to], ".")
		m.cur = to
		return m, tea.Sequence(m.send("playlist.move", m.pl, from, dest), m.fetchList("playlist", "playlist.show", m.pl))
	case "0":
		if m.mode == "eq" {
			eq := append([]float64{0, 0, 0}, m.st.EQ...)[len(m.st.EQ):]
			eq[m.band] = 0
			return m, m.send2(eqReq(eq))
		}
	}
	return m, nil
}

// playlistName strips the track count from a playlists row: "Friday Mix (12)" -> "Friday Mix".
func playlistName(row string) string {
	if i := strings.LastIndex(row, " ("); i > 0 {
		return row[:i]
	}
	return row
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
	if strings.HasPrefix(m.st.Scan, "scanning") {
		line(dim + m.st.Scan + reset)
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
	line(dim + "  transition: " + m.st.Transition + reset)
	line("")
	if len(m.art) > 0 && w >= 70 { // cover in the top right, beside the header lines
		hdr := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
		b.Reset()
		for i, l := range hdr {
			if i < len(m.art) {
				l = pad(l, w-2*artRows-1) + " " + m.art[i]
			}
			b.WriteString(l + "\n")
		}
	}

	title := map[string]string{"main": "Up next", "eq": "Up next", "search": "Search", "playlists": "Playlists", "playlist": "Playlist: " + m.pl, "history": "History (7 days)", "help": "Keys"}[m.mode]
	line(bold + "── " + title + " " + strings.Repeat("─", max(0, w-len(title)-5)) + reset)
	if m.mode == "search" || m.typing {
		cursor := ""
		if m.typing {
			cursor = "▏"
		}
		line(map[bool]string{true: "  search: ", false: "  new playlist name: "}[m.mode == "search"] + m.input + cursor)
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
		switch {
		case len(m.list) > 0 || m.mode == "search":
		case m.mode == "main" || m.mode == "eq":
			line(dim + fmt.Sprintf("  nothing queued · library: %d tracks", m.st.Library) + reset)
			if m.st.Library == 0 {
				line("  the library is empty: is the first scan still running? (see the line above / clidj status)")
			} else {
				line("  L play the whole library (shuffled) · / search · p playlists")
			}
		default:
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
func fit(s string, w int) string { s, _ = fitN(s, w); return s }

// pad is fit, then spaces up to w visible runes.
func pad(s string, w int) string {
	s, n := fitN(s, w)
	return s + strings.Repeat(" ", w-n)
}

// fitN is fit, also returning the visible width.
func fitN(s string, w int) (string, int) {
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
	return out.String() + reset, n
}

var footer = map[string]string{
	"main":      "s skip · enter play next · x remove · L play library · / search · p playlists · h history · e EQ · r repeat · b beatmatch/crossfade · t on/off air · [ ] duck · ? help · q quit",
	"eq":        "←→ band · ↑↓ ±1 dB · 0 reset band · esc done",
	"search":    "type, enter to search · ↑↓ select · enter play next · a add to queue · + add to playlist · / new search · esc back",
	"playlists": "enter open · P play · S toggle shuffle · M toggle mix · n new playlist · esc back",
	"playlist":  "enter play track next · P play playlist · K/J or shift+↑↓ move · x remove · / then + adds tracks · esc back",
	"history":   "esc back",
	"help":      "esc back",
}

const helpText = `s        skip to the next track (crossfade)
enter    play the selected track next
x        remove the selected track from the queue
L        play the whole library, shuffled
M        mix on/off for L and P: orders by key and tempo (harmonic mixing)
/        search the library; then a = add to queue, enter = play next,
         + = add to the playlist you opened last
p        playlists: enter opens one, P plays it (S toggles shuffle), n makes a new one;
         smart playlists (made with clidj playlist.smart) show "smart" and can't be edited here
         in a playlist: K/J (or shift+up/down) move a track, x removes it, P plays it
h        what played in the last 7 days
e        master EQ: left/right picks a band, up/down changes it by 1 dB
r        repeat: off -> all -> one
b        transitions: beatmatch <-> crossfade (from the next track change;
         lengths: clidj transition beats=<n> crossfade=<seconds>)
t        go on air / off air (connect / disconnect Icecast)
[ ]      music level while you talk on the voice input (duck)
q        quit (the stream keeps going: it's the daemon that plays)`
