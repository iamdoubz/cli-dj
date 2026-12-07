# Spike 01: the streaming pipeline the daemon will generate (PLAN.md section 3), minus beatmatch.
# track source (asks "daemon") -> crossfade -> master EQ -> voice-over ducking -> limiter -> 3 mounts

settings.server.socket := true
settings.server.socket.path := "/run/liq/liq.sock"
settings.server.socket.permissions := 438  # 0o666: spike only; production keeps 0o600 + same user

ice_host = environment.get(default="icecast", "ICE_HOST")
ice_pass = environment.get(default="hackme", "ICE_PASS")

# 1. "Daemon" hands out the next track (here: a shell script). Production: `clidj next`.
def next_track() =
  uri = string.trim(process.read("sh /tmp/s/next.sh"))
  log.important(label="clidj", "next: #{uri}")
  request.create(uri)
end
music = request.dynamic(prefetch=1, next_track)

# 2. Skip silence comes from cue points in the annotate: URI; plain fixed-length crossfade.
music = cross(duration=4., fun (a, b) -> add(normalize=false, [fade.out(duration=4., a.source), fade.in(duration=4., b.source)]), music)

# 3. Master EQ: DJ-style 3-band (split into bands, gain each, sum). Native operators only:
# chaining ffmpeg filter graphs around input.harbor fails ("Cannot unify two nested clocks").
# Gains are getters, so they can change at runtime (server command below) and per transition (bass swap).
eq_low = ref(float_of_string(environment.get(default="0", "EQ_LOW")))
eq_mid = ref(float_of_string(environment.get(default="0", "EQ_MID")))
eq_high = ref(float_of_string(environment.get(default="0", "EQ_HIGH")))
def lr4_low(f, s) = filter.iir.butterworth.low(frequency=f, order=2, filter.iir.butterworth.low(frequency=f, order=2, s)) end
def lr4_high(f, s) = filter.iir.butterworth.high(frequency=f, order=2, filter.iir.butterworth.high(frequency=f, order=2, s)) end
def eq3(~low, ~mid, ~high, s) =
  add(normalize=false, [
    amplify({lin_of_dB(low())}, lr4_low(250., s)),
    amplify({lin_of_dB(mid())}, lr4_high(250., lr4_low(4000., s))),
    amplify({lin_of_dB(high())}, lr4_high(4000., s))
  ])
end
# Now playing (production: daemon writes this; spike proves the hook). Must hook the music source:
# track marks don't survive smooth_add (voice-over), so radio.on_track never fires.
music.on_track(synchronous=false, fun (m) -> begin
  file.write(data=json.stringify({title=m["title"], artist=m["artist"], album=m["album"]}), "/tmp/now-playing.json")
  log.important(label="clidj", "now playing: #{m['artist']} - #{m['title']}")
end)

music = mksafe(music)
music = eq3(low=eq_low, mid=eq_mid, high=eq_high, music)
server.register("eq", usage="eq <low_db> <mid_db> <high_db>", description="Set master EQ", fun (arg) -> begin
  v = list.map(float_of_string, string.split(separator=" ", arg))
  eq_low := list.nth(v, 0)
  eq_mid := list.nth(v, 1)
  eq_high := list.nth(v, 2)
  "ok"
end)

# 4. Voice-over: any Icecast source client connects to harbor :8005/live; music ducks to 25 %.
live = input.harbor("live", port=8005, password=ice_pass)
radio = smooth_add(duration=0.5, p=0.25, normal=music, special=live)

# 5. Limiter last, so the summed music + voice never clips. limit() is a compressor (50 ms attack),
# so a hard clip() catches whatever overshoots during the attack.
radio = clip(limit(threshold=-1., radio))

# 7. Outputs with reconnect: 2, 4, 8, 16, 32 s, then give up.
def to_icecast(fmt, mount, s) =
  failures = ref(0)
  o = output.icecast(fmt, host=ice_host, port=8000, password=ice_pass, mount=mount, name="clidj spike", s)
  o.on_error(synchronous=true, fun (~restart_in, err) -> begin
    failures := failures() + 1
    if failures() > 5 then
      log.important(label="clidj", "#{mount}: giving up after 5 retries (#{err})")
      restart_in(null)
    else
      d = list.nth([2., 4., 8., 16., 32.], failures() - 1)
      log.important(label="clidj", "#{mount}: error, retry #{failures()} in #{d}s")
      restart_in(d)
    end
  end)
  o.on_connect(synchronous=true, fun () -> failures := 0)  # on_start does not fire on reconnect
end
to_icecast(%mp3(bitrate=192), "stream.mp3", radio)
to_icecast(%fdkaac(bitrate=128), "stream.aac", radio)
to_icecast(%opus(bitrate=96, samplerate=48000), "stream.opus", radio)

