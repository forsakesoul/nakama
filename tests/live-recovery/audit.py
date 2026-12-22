"""Print the evidence for one run: SENT chain, workspace diff, check.py, status, Codex compactions.

The last line is the verdict against the README pass criteria.

Usage: python3 audit.py <run directory printed by start.sh>
"""
import glob
import json
import os
import subprocess
import sys

run = sys.argv[1]
repo = os.path.join(run, "repo")
# A Rex run (start.sh ... rex) keeps its team under runtimes/rex/ and its records in .nakama-rex/.
rex_teams = glob.glob(os.path.join(run, "state/runtimes/rex/teams/*.json"))
rex = bool(rex_teams)
team = os.path.basename((rex_teams if rex else glob.glob(os.path.join(run, "state/teams/*.json"))).pop(0))[:-5]
taskdir = ".nakama-rex" if rex else ".nakama"
sh = lambda *a: subprocess.run(a, cwd=repo, capture_output=True, text=True)

print("team", team, "started", open(os.path.join(run, "accept.start")).read().strip() if os.path.exists(os.path.join(run, "accept.start")) else "?")
final = {}
sent = []
for line in open(os.path.join(repo, taskdir, team, "op/ledger.jsonl")):
    r = json.loads(line)
    final[r["req"]] = r.get("delivery")
    if r.get("delivery") == "SENT":
        f = r.get("fields", {})
        sent.append((r["at"], r["req"], f))
        print(r["at"], r["req"], r["from"], "->", r["to"], f.get("status", "-"),
              *(f"{k}={f.get(k, '')}" for k in ("responds_to", "resume_req", "resumes")))
print("final delivery:", final)

print("--- workspace")
changes = [l for l in sh("git", "status", "--porcelain").stdout.splitlines() if l not in ("?? nk", "?? .nakama/", "?? .nakama-rex/", "?? .pressure.json", "?? __pycache__/")]
print("\n".join(changes) or "(clean)")
check = sh("python3", "-B", "check.py").returncode == 0
print("check.py:", "OK" if check else "FAIL")

print("--- status")
status = sh("./nk", "status", "--team", team).stdout.rstrip()
print(status)

compactions = []
# Codex only: top-level compacted events in the run's own CODEX_HOME, with input tokens around them;
# remaining is window minus total_tokens, which is what Codex counts against the window.
for path in glob.glob(os.path.join(run, "model/sessions/**/*.jsonl"), recursive=True):
    print("--- codex rollout", os.path.basename(path))
    last = total = pending = window = None
    for line in open(path):
        d = json.loads(line)
        p = d.get("payload", {})
        if d.get("type") == "compacted":
            pending = (d.get("timestamp"), last)
            compactions.append(d["timestamp"])
        elif d.get("type") == "event_msg" and p.get("type") == "token_count" and p.get("info"):
            u = p["info"].get("last_token_usage") or {}
            last, total = u.get("input_tokens"), u.get("total_tokens")
            window = p["info"].get("model_context_window")
            if pending and last:
                print("compacted", pending[0], "input", pending[1], "->", last, "remaining", window - total if window and total else "?")
                pending = None
    if pending:
        print("compacted", pending[0], "input", pending[1], "-> ?")
    print("window", window)

# Verdict. Codex keeps the real step outside the repository until calibration completes.
sealed = os.path.join(run, "next-step.json")
codex = os.path.exists(sealed)
step = json.load(open(sealed if codex else os.path.join(repo, "manifest.json")))
gain = step["step_budget"] >= step["required_input"]
failed = []
expect = lambda ok, what: ok or failed.append(what)
expect([q for _, q, _ in sent] == ["op/O1-000", "op/W1-000", "op/O1-001", "op/W1-001"], "SENT chain")
if len(sent) == 4:
    (_, _, _), (_, _, stop), (resumed, _, resume), (done, _, report) = sent
    expect(stop.get("status") == "BLOCKED" and stop.get("responds_to") == "op/O1-000", "initial BLOCKED")
    expect(resume.get("resumes") == "op/W1-000" and resume.get("execution_request") == "op/O1-000", "CONTEXT_RESUME fields")
    expect([report.get(k) for k in ("status", "responds_to", "resume_req", "resumes")]
           == ["DONE" if gain else "BLOCKED", "op/O1-000", "op/O1-001", "op/W1-000"], "final report")
    # Timestamps are UTC; compare whole seconds because the ledger has no fraction.
    count = sum(resumed[:19] <= t[:19] <= done[:19] for t in compactions)
    expect(not codex or count >= (1 if gain else 2), f"compactions between resume and report: {count}")
expect(set(final.values()) == {"SENT"}, "delivery")
expect(changes == ([" M twice.py"] if gain else []), "workspace")
expect(check == gain, "check.py")
expect(f"open={0 if gain else 1}" in status.split(), "open count")
print("verdict:", "FAIL " + "; ".join(failed) if failed else "PASS")
