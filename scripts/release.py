#!/usr/bin/env python3
"""Build the four release assets and their download manifest on macOS."""
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

os.chdir(Path(__file__).resolve().parents[1])
version, output = sys.argv[1:]
if not re.fullmatch(r"(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)", version):
    raise SystemExit("Supply a stable release version such as 0.1.0.")
if sys.platform != "darwin":
    raise SystemExit("Use macOS to ad-hoc sign both macOS assets.")
root = Path.cwd()
env = dict(os.environ)
for key, default in (("GOPATH", root / ".tooling/gopath"), ("GOCACHE", root / ".tooling/gocache"),
                     ("GOTOOLCHAIN", "go1.27.0")):
    env.setdefault(key, str(default))
dest = Path(output).resolve()
if dest.exists():
    raise SystemExit("Choose a new output directory.")
dest.parent.mkdir(parents=True, exist_ok=True)
subprocess.run(["sh", "scripts/upstream.sh", "prepare"], env=env, check=True)
with tempfile.TemporaryDirectory(dir=dest.parent) as work:
    work = Path(work)
    overlay = subprocess.check_output(["python3", "scripts/resolver-overlay.py", str(work / "overlay")], env=env, text=True).strip()
    asset_dir = work / "assets"
    asset_dir.mkdir()
    manifest = {"version": version, "files": {}}
    notices = subprocess.check_output(["python3", "scripts/notices.py", overlay], env=env)
    if notices != Path("cmd/shared-tsserver/THIRD_PARTY_NOTICES.txt").read_bytes():
        raise SystemExit("The committed third-party notices must be regenerated.")
    for system in ("darwin", "linux"):
        for arch, goarch in (("arm64", "arm64"), ("x64", "amd64")):
            target = f"{system}-{arch}"
            binary = work / "shared-tsserver"
            subprocess.run(["go", "build", "-overlay", overlay, "-trimpath", "-buildvcs=false",
                            "-ldflags", f"-buildid= -X main.releaseVersion={version}", "-o", str(binary),
                            "./cmd/shared-tsserver"], env=dict(env, GOOS=system, GOARCH=goarch, CGO_ENABLED="0"), check=True)
            if system == "darwin":
                subprocess.run(["codesign", "--force", "--sign", "-", "--timestamp=none",
                                "--identifier", "com.shared-tsserver.cli", str(binary)], check=True)
                subprocess.run(["codesign", "--verify", "--strict", str(binary)], check=True)
                if os.uname().machine == goarch:
                    identity = json.loads(subprocess.check_output([binary, "version", "--json"]))
                    if identity["version"] != version or identity["name"] != "shared-tsserver":
                        raise SystemExit("Unexpected release identity.")
                    manifest["protocol"] = identity["protocol"]
            name = f"shared-tsserver-{target}.gz"
            with (asset_dir / name).open("wb") as raw:
                with gzip.GzipFile(filename="", fileobj=raw, mode="wb", mtime=0) as compressed:
                    with binary.open("rb") as source:
                        shutil.copyfileobj(source, compressed)
            blob = (asset_dir / name).read_bytes()
            manifest["files"][target] = {"name": name, "size": len(blob), "sha256": hashlib.sha256(blob).hexdigest()}
    if "protocol" not in manifest:
        raise SystemExit("Native macOS version probe did not run.")
    (asset_dir / "latest.json").write_text(json.dumps(manifest, sort_keys=True, indent=2) + "\n")
    asset_dir.rename(dest)
