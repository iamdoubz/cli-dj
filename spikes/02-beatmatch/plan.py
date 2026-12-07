"""Compute a beatmatch transition plan from tracks.json and write plan.json (read by decks.liq).

This is the job the Go daemon's planner will do; kept in Python for the spike.
Plan (PLAN.md 8.2): N beats of transition; both tracks follow tempo ramp T(t) bpmA -> bpmB.
Because each track plays at T(t)/its_bpm, A consumes exactly N beats of A and B exactly N beats of B.

usage: python plan.py <workdir> <beats>
"""
import json, sys

work, N = sys.argv[1], int(sys.argv[2])
m = json.load(open(f"{work}/tracks.json"))
a, b = m["a"], m["b"]
pa, pb = 60 / a["bpm"], 60 / b["bpm"]
L = N * 60 / ((a["bpm"] + b["bpm"]) / 2)  # wall-clock transition length

# A: start the transition on a beat, so that N beats of A still remain before the last beat.
k = len(a["beats"]) - 1 - N
start_a = a["beats"][k]
cue_out_a = start_a + N * pa
target_b = next(x for x in b["beats"] if x >= 0.5)  # B's first audible beat; >= 0.5 s leaves room to pre-roll

plan = {"bpm_a": a["bpm"], "bpm_b": b["bpm"], "N": N, "L": L, "start_a": start_a, "cue_out_a": cue_out_a, "target_b": target_b,
        "consumed_a": N * pa, "consumed_b": N * pb}
json.dump(plan, open(f"{work}/plan.json", "w"), indent=1)
print(json.dumps(plan, indent=1))
