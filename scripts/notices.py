"""Collect notices from the modules compiled into the four release targets."""
import os
from pathlib import Path
import subprocess
import sys

def go(*args, env=None):
    return subprocess.check_output(["go", *args], text=True, env=env).strip()

modules = set()
for system in ("darwin", "linux"):
    for cpu in ("arm64", "amd64"):
        env = dict(os.environ, GOOS=system, GOARCH=cpu, CGO_ENABLED="0")
        for line in go("list", "-deps", "-overlay", sys.argv[1], "-f",
                       '{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Version}}\t{{.Dir}}{{end}}{{end}}',
                       "./cmd/shared-tsserver", env=env).splitlines():
            if line:
                modules.add(tuple(line.split("\t")))
modules.add(("Go toolchain and standard library", go("env", "GOVERSION"), go("env", "GOROOT")))
sections = ["Third-party licenses and notices for shared-tsserver."]
for module, version, directory in sorted(modules):
    if module == "github.com/microsoft/TypeScript/tsc":
        root = Path(directory).parent
        version = Path("upstream.pin").read_text().strip()
        files = [root / "LICENSE.txt", root / "NOTICE.txt", Path(directory) / "internal/bundled/CopyrightNotice.txt"]
    else:
        root = Path(directory)
        files = sorted(p for p in root.iterdir() if p.is_file()
                       and p.name.upper().startswith(("LICENSE", "COPYING", "NOTICE", "PATENTS", "COPYRIGHT")))
        if not any(p.name.upper().startswith(("LICENSE", "COPYING")) for p in files):
            raise SystemExit(f"No license found for {module} {version}")
    for file in files:
        sections.append(f"--- {module} {version} / {file.name} ---\n\n{file.read_text().strip()}")
print("\n\n".join(sections))
