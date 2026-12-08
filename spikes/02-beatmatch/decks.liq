# Spike: two-deck beatmatch, rendered offline to /work/out_decks_<STRETCH>.wav
#
# Findings that shaped this:
#  - soundtouch/stretch inside cross() -> "Clock unification error", so each deck gets its own stretcher.
#  - request.queue push -> play latency is non-deterministic, so deck B is pushed early and held
#    behind a gate that opens on an exact main-clock frame.
#  - cue_in seeks are inaccurate on lossy formats (mp3 +112 ms, aac +156 ms, opus -190 ms), so B is
#    never seeked: it plays from the file start, muted ("pre-roll"), at a rate chosen so it reaches
#    its target beat exactly at transition start. That rate also absorbs the sub-frame remainder
#    (the gate can only open on a frame boundary) and warms soundtouch up before B is audible.
#
#   STRETCH = soundtouch | none    FRAME = frame duration (s)    LATENCY = gate->output latency (s)

mode = environment.get(default="soundtouch", "STRETCH")
settings.frame.duration := float_of_string(environment.get(default="0.04", "FRAME"))
latency = float_of_string(environment.get(default="0.", "LATENCY"))
fd = settings.frame.duration()
ext = environment.get(default="wav", "EXT")

let json.parse (plan :
  {bpm_a: float, bpm_b: float, L: float, start_a: float, cue_out_a: float, target_b: float}
) = file.contents("/work/plan.json")

frames = ref(0)
def now() = float(frames()) * fd end

t = ref(-1000.)  # seconds since the planned transition start (main clock); < 0 = not yet
def ramp() = if t() < 0. then 0. elsif t() >= plan.L then 1. else t() / plan.L end end
def tempo() = plan.bpm_a + (plan.bpm_b - plan.bpm_a) * ramp() end
def rate_a() = tempo() / plan.bpm_a end
preroll_rate = ref(1.)
def rate_b() = if t() < 0. then preroll_rate() else tempo() / plan.bpm_b end end
def gain_a() = 1. - ramp() end
def gain_b() = if t() < 0. then 0. else 1. end end

def warp(rate, s) =
  if mode == "soundtouch" then soundtouch(tempo={rate()}, s) else s end
end

deck_a = request.queue(id="deck_a")
deck_b = request.queue(id="deck_b")
open_at = ref(-1)  # main-clock frame at which deck B's gate opens
gated_b = switch(track_sensitive=false, [({open_at() >= 0 and frames() >= open_at()}, deck_b)])

sa = amplify({gain_a()}, warp(rate_a, deck_a))
mix = add(normalize=false, [sa, amplify({gain_b()}, warp(rate_b, gated_b))])

deck_a.push(request.create('annotate:liq_cue_out="#{plan.cue_out_a}":/work/a.#{environment.get(default=ext, "EXT_A")}'))

# Once A has played a bit, schedule B. sa.elapsed() is A's output-side position; before the
# ramp A plays at rate 1, so A's file position is elapsed (A has no cue_in here).
def schedule() =
  ts = now() + (plan.start_a - sa.elapsed())  # main-clock time A reaches its planned beat
  rate0 = plan.bpm_a / plan.bpm_b
  n = int(floor((ts - latency - plan.target_b / rate0) / fd))  # gate opens on this frame...
  p = ts - latency - float(n) * fd                              # ...giving p seconds of pre-roll
  preroll_rate := plan.target_b / p                             # B covers target_b in exactly p
  log.important(label="clidj", "A at #{sa.elapsed()}s: ts=#{ts} open frame #{n} preroll #{p}s at rate #{preroll_rate()} (mode=#{mode} frame=#{fd} latency=#{latency})")
  deck_b.push(request.create('/work/b.#{environment.get(default=ext, "EXT_B")}'))
  open_at := n
  t := now() - ts
end

mix.on_frame(synchronous=true, fun () -> begin
  frames := frames() + 1
  t := t() + fd
  if open_at() < 0 and sa.elapsed() >= 10. then schedule() end
end)

# SYNC=none renders fast but request preparation runs in wall-clock time, so with slow-to-probe
# files (m4a) B may not be ready when the gate opens. SYNC=auto renders in real time, like production.
clock.assign_new(sync=environment.get(default="none", "SYNC"), [mix])
o = output.file(%wav, "/work/out_decks_#{mode}.wav", fallible=true, mix)
o.on_stop(synchronous=true, shutdown)
thread.run(delay=120., shutdown)
