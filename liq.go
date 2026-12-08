package main

import (
	"bufio"
	_ "embed"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"time"
)

//go:embed engine.liq
var engineTmpl string

func (d *Daemon) liqSock() string {
	return filepath.Join(filepath.Dir(d.cfg.Daemon.Socket), "engine.sock")
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (d *Daemon) writeEngine(path string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	t, err := template.New("engine").Delims("[[", "]]").Funcs(template.FuncMap{
		"q":    strconv.Quote,
		"song": songExpr,
		"f": func(v float64) string {
			return strconv.FormatFloat(v, 'f', -1, 64) + map[bool]string{true: ".", false: ""}[v == float64(int64(v))]
		},
		"enc": func(o struct {
			Mount   string
			Format  string
			Bitrate int
		}) string {
			switch o.Format {
			case "aac":
				return fmt.Sprintf("%%fdkaac(bitrate=%d)", o.Bitrate)
			case "opus":
				return fmt.Sprintf("%%opus(bitrate=%d, samplerate=48000)", o.Bitrate)
			}
			return fmt.Sprintf("%%mp3(bitrate=%d)", o.Bitrate)
		},
	}).Parse(engineTmpl)
	if err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return t.Execute(f, map[string]any{
		"Cfg":      d.cfg,
		"LiqSock":  d.liqSock(),
		"ClidjCmd": shellQuote(exe) + " --socket " + shellQuote(d.cfg.Daemon.Socket),
	})
}

// superviseEngine (re)generates the script and keeps Liquidsoap running, restarting it with backoff.
func (d *Daemon) superviseEngine() {
	script := filepath.Join(filepath.Dir(d.cfg.Daemon.DB), "engine.liq")
	backoff := time.Second
	for {
		if err := d.writeEngine(script); err != nil {
			log.Fatalf("engine script: %v", err)
		}
		d.resume()
		start := time.Now()
		cmd := exec.Command(d.cfg.Daemon.Liquidsoap, script)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		err := cmd.Run()
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		log.Printf("engine exited (%v); restarting in %s", err, backoff)
		time.Sleep(backoff)
		backoff = min(backoff*2, time.Minute)
	}
}

// liq sends one command to Liquidsoap's server socket and returns the reply.
func (d *Daemon) liq(cmd string) (any, error) {
	c, err := net.DialTimeout("unix", d.liqSock(), 2*time.Second)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(c, "%s\nquit\n", cmd)
	var out []string
	sc := bufio.NewScanner(c)
	for sc.Scan() && sc.Text() != "END" {
		out = append(out, sc.Text())
	}
	return strings.Join(out, "\n"), nil
}

var metaVar = regexp.MustCompile(`\$(\w+)`)

// songExpr turns a metadata format like "$artist <-|-> $title" into a Liquidsoap string expression
// over the metadata m: "" ^ m["artist"] ^ " <-|-> " ^ m["title"].
func songExpr(format string) string {
	parts, last := []string{`""`}, 0
	for _, m := range metaVar.FindAllStringSubmatchIndex(format, -1) {
		parts = append(parts, strconv.Quote(format[last:m[0]]), "m["+strconv.Quote(format[m[2]:m[3]])+"]")
		last = m[1]
	}
	return strings.Join(append(parts, strconv.Quote(format[last:])), " ^ ")
}
