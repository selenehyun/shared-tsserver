"""Reject newly skipped or removed upstream cases when changing compiler pins."""
import gzip
import json
from pathlib import Path
import sys

def statuses(path):
    with gzip.open(path, "rt") as stream:
        return {(e["Package"], e["Test"]): e["Action"] for line in stream
                if (e := json.loads(line)).get("Test") and e["Action"] in ("pass", "skip", "fail")}

old, new = (Path(arg) for arg in sys.argv[1:])
baselines = sorted(old.glob("*-baseline.jsonl.gz"))
if not baselines or {p.name for p in baselines} != {p.name for p in new.glob("*-baseline.jsonl.gz")}:
    raise SystemExit("Missing upstream baseline suite results")
for baseline in baselines:
    a, b = statuses(baseline), statuses(new / baseline.name)
    regressions = a.keys() - b.keys() | {key for key, state in b.items() if state == "skip" and a.get(key) != "skip"}
    if regressions:
        raise SystemExit(f"{baseline.name}: removed or newly skipped tests: {sorted(regressions)[:20]}")
