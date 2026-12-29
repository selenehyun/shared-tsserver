"""Publish the exact tarballs prepared here, resuming only identical versions."""
import json
from pathlib import Path
import re
import subprocess
import sys
import tempfile


def run(*args):
    return subprocess.check_output(["npm", *args], text=True)


version = run("--version").strip()
match = re.fullmatch(r"(\d+)\.(\d+)\.(\d+)", version)
if not match or tuple(map(int, match.groups())) < (11, 5, 1):
    raise SystemExit("npm publishing requires npm 11.5.1 or newer.")

packages = Path(sys.argv[1]).resolve()
with tempfile.TemporaryDirectory() as temp:
    for package in [*sorted(packages.glob("shared-tsserver-*")), packages / "shared-tsserver"]:
        [packed] = json.loads(run("pack", str(package), "--json", "--ignore-scripts", "--pack-destination", temp))
        spec = f"{packed['name']}@{packed['version']}"
        view = subprocess.run(["npm", "view", spec, "dist.integrity", "--json", "--prefer-online"],
                              text=True, capture_output=True)
        if view.returncode == 0:
            if json.loads(view.stdout) != packed["integrity"]:
                raise SystemExit(f"Published integrity differs for {spec}.")
            print(f"Already published with identical integrity: {spec}", flush=True)
        elif json.loads(view.stdout).get("error", {}).get("code") == "E404":
            subprocess.run(["npm", "publish", str(Path(temp) / packed["filename"]),
                            "--access", "public", "--provenance", "--ignore-scripts"], check=True)
        else:
            raise SystemExit(view.stderr or view.stdout)
