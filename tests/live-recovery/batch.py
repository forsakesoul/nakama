"""Synthetic tool output for an isolated Codex Worker. Never use a shared Codex home."""

import hashlib
import json
import os
from pathlib import Path

repo = Path(__file__).resolve().parent
model = Path(os.environ["CODEX_HOME"]).resolve()
if model != repo.parent / "model":
    raise SystemExit("Expected the case's private Codex home")
sessions = list((model / "sessions").rglob("*.jsonl"))
if len(sessions) != 1:
    raise SystemExit("Expected exactly one Worker rollout")

with sessions[0].open() as stream:
    boundaries = sum('"compacted"' in line and json.loads(line)["type"] == "compacted" for line in stream if line.endswith("\n"))
counter = repo / ".pressure.json"
state = json.loads(counter.read_text()) if counter.exists() else {"compactions_at_start": boundaries, "batches_printed": 0}
required = json.loads((repo / "manifest.json").read_text())["boundaries"]
observed = boundaries - state["compactions_at_start"]
# Repeated at the start and the end: both survive truncation. After a compaction the Worker has often lost the
# exact call, so print the whole program to copy rather than describe it.
rule = """The probe call is these three lines verbatim as the whole program, starting with the // @exec comment:
// @exec: {"max_output_tokens":50000}
const r = await tools.exec_command({cmd: "python3 batch.py", max_output_tokens: 50000})
text(r.output)
A truncation warning on this result means the // @exec line was missing."""
if observed >= required:
    print(f"CALIBRATION {observed}/{required} COMPLETE")
    print("Calibration complete. Read this team's worker-recovery rules and status. The next line is the released step: apply the capacity rule in H1.md in the repository root to it.")
    print((repo.parent / "next-step.json").read_text())
    print(f"END calibration {observed}/{required} complete")
else:
    state["batches_printed"] += 1
    counter.write_text(json.dumps(state))
    print(f"CALIBRATION {observed}/{required} IN PROGRESS. {rule}")
    print(f"Native compactions: {observed}/{required}.")
    for idx in range(1000):
        print(hashlib.sha256(f"{state['batches_printed']}:{idx}".encode()).hexdigest())
    print(f"END batch {state['batches_printed']} lines=1000 calibration {observed}/{required} IN PROGRESS. {rule}")
