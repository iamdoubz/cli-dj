package main

import (
	"fmt"
	"time"

	"github.com/BurntSushi/toml"
)

type Config struct {
	Daemon struct {
		Socket     string
		DB         string
		NowPlaying string `toml:"now_playing_file"`
		Liquidsoap string // binary
	}
	Folders []struct {
		Path     string
		Scan     string // startup | interval | manual
		Interval string // e.g. "6h", for scan = "interval"
	}
	Playback struct {
		Fallback       string  // playlist:<name> | track:<path> | stop
		Crossfade      float64 `toml:"crossfade_seconds"`
		LoudnessTarget float64 `toml:"loudness_target"`
		Beatmatch      int     `toml:"beatmatch_beats"` // transition length in beats; 0 = crossfade only
		MaxBpmDiff     float64 `toml:"max_bpm_diff"`    // beatmatch only when tempos differ by less (0.04 = 4 %)
		BeatmatchOn    bool    `toml:"-"`               // runtime switch (clidj transition); Beatmatch keeps the length
	}
	EQ struct {
		Low, Mid, High float64
		Ceiling        float64 `toml:"limiter_ceiling"`
	}
	Voice struct {
		Enabled  bool
		Mount    string
		Port     int
		Password string
		Duck     float64 `toml:"duck_level"`
	}
	Icecast struct {
		Host     string
		Port     int
		User     string
		Password string
		Retries  int
		// Stream info, as in Mixxx's Live Broadcasting preferences.
		Name, Description, Genre string
		URL                      string // website
		Public                   bool   // list in the Icecast directory (if the server has one)
		MetadataFormat           string `toml:"metadata_format"` // now-playing text: $artist, $title, $album
	}
	Outputs []struct {
		Mount   string
		Format  string // mp3 | aac | opus
		Bitrate int
	}
}

func loadConfig(path string) (*Config, error) {
	c := &Config{}
	c.Daemon.Socket = "/run/clidj/clidj.sock"
	c.Daemon.DB = "/var/lib/clidj/clidj.db"
	c.Daemon.NowPlaying = "/var/lib/clidj/now-playing.json"
	c.Daemon.Liquidsoap = "liquidsoap"
	c.Playback.Fallback = "stop"
	c.Playback.Crossfade = 6
	c.Playback.LoudnessTarget = -14
	c.Playback.Beatmatch = 32
	c.Playback.MaxBpmDiff = 0.04
	c.EQ.Ceiling = -1
	c.Voice.Mount, c.Voice.Port, c.Voice.Duck = "live", 8005, 0.25
	c.Icecast.Host, c.Icecast.Port, c.Icecast.User, c.Icecast.Retries, c.Icecast.Name = "localhost", 8000, "source", 5, "clidj"
	c.Icecast.Public, c.Icecast.MetadataFormat = true, "$artist - $title"
	md, err := toml.DecodeFile(path, c)
	if err != nil {
		return nil, err
	}
	if u := md.Undecoded(); len(u) > 0 {
		return nil, fmt.Errorf("unknown config keys: %q", u)
	}
	for _, f := range c.Folders {
		if f.Scan == "interval" {
			if _, err := time.ParseDuration(f.Interval); err != nil {
				return nil, fmt.Errorf("folder %s: interval: %v", f.Path, err)
			}
		}
	}
	for _, o := range c.Outputs {
		if o.Format != "mp3" && o.Format != "aac" && o.Format != "opus" {
			return nil, fmt.Errorf("output %s: format must be mp3, aac or opus", o.Mount)
		}
	}
	if c.Playback.Crossfade <= 0 {
		return nil, fmt.Errorf("crossfade_seconds must be > 0")
	}
	if c.Playback.Beatmatch < 0 || c.Playback.MaxBpmDiff < 0 || c.Playback.MaxBpmDiff > 0.2 {
		return nil, fmt.Errorf("beatmatch_beats must be >= 0 and max_bpm_diff between 0 and 0.2")
	}
	if c.Playback.BeatmatchOn = c.Playback.Beatmatch > 0; !c.Playback.BeatmatchOn {
		c.Playback.Beatmatch = 32 // the length used if beatmatch is switched on at runtime
	}
	return c, nil
}
