import gzip
import json
import os
import subprocess
import sys
from pathlib import Path

project = Path(__file__).resolve().parents[1]
upstream = project / ".tooling/upstream"
out = Path(os.environ.get("TS_UPSTREAM_TEST_RESULTS", project / ".tooling/test-results")).resolve()
out.mkdir(parents=True, exist_ok=True)
client = "tsc/internal/testutil/lsptestutil/lspclient.go"
clean = subprocess.check_output(["git", "show", f"HEAD:{client}"], cwd=upstream, text=True)

def insert(text, anchor, addition):
    if text.count(anchor) != 1:
        raise SystemExit(f"Upstream adapter anchor changed: {anchor!r}")
    return text.replace(anchor, anchor + addition)

shared = insert(clean, '\t"github.com/microsoft/TypeScript/tsc/internal/lsp"\n',
                '\t"github.com/microsoft/TypeScript/tsc/internal/project"\n')
anchor = '// NewLSPClient creates'
shared = shared.replace(anchor,
    'var sharedParseCache = project.NewParseCache(project.RefCountCacheOptions{})\n\n' + anchor, 1)
shared = insert(shared, '\tserverOpts.Out = transport.serverOut\n',
    '\tif serverOpts.ParseCache == nil { serverOpts.ParseCache = sharedParseCache }\n')

suites = {
    "project": "./internal/project/...",
    "lsp": "./internal/lsp",
    "api": "./internal/api/...",
    "fourslash": "./internal/fourslash/tests",
    "compiler": "./internal/testrunner",
}

def run(variant, source, suite, package):
    replacement = out / f"{variant}.go"
    replacement.write_text(source)
    overlay = out / f"{variant}.json"
    replacements = {}
    if variant == "shared" and (resolver := os.environ.get("TS_RESOLVER_OVERLAY")):
        replacements = json.loads(Path(resolver).read_text())["Replace"]
    replacements[str((upstream / client).resolve())] = str(replacement)
    overlay.write_text(json.dumps({"Replace": replacements}))
    cmd = ["go", "test", "-overlay", str(overlay), "-json", "-count=1",
           "-p", "1", "-parallel", "2", "-timeout", "20m", package]
    env = dict(os.environ, GOMAXPROCS="2", GOMEMLIMIT="1400MiB", GOPROXY="off")
    statuses = {}
    if os.getloadavg()[0] > 60:
        raise SystemExit("load guard: stopped before starting another suite")
    with gzip.open(out / f"{suite}-{variant}.jsonl.gz", "wt", compresslevel=1) as log:
        with subprocess.Popen(cmd, cwd=(upstream / "tsc").resolve(), stdout=subprocess.PIPE,
                              env=env, text=True) as process:
            for line in process.stdout:
                log.write(line)
                event = json.loads(line)
                if event.get("Test") and event["Action"] in ("pass", "fail", "skip"):
                    statuses[event["Package"], event["Test"]] = event["Action"]
            rc = process.wait()
    totals = {status: list(statuses.values()).count(status) for status in ("pass", "fail", "skip")}
    print(suite, variant, rc, totals, flush=True)
    return rc, statuses

ok = True
for suite in sys.argv[1:] or suites:
    baseline, a = run("baseline", clean, suite, suites[suite])
    service, b = run("shared", shared, suite, suites[suite])
    diff = [{"package": key[0], "test": key[1], "baseline": a.get(key), "shared": b.get(key)}
            for key in sorted(a.keys() | b.keys()) if a.get(key) != b.get(key)]
    (out / f"{suite}-diff.json").write_text(json.dumps(diff, indent=2) + "\n")
    ok = ok and baseline == service == 0 and not diff and bool(a)
raise SystemExit(0 if ok else 1)
