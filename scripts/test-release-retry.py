"""Exercise both release retry paths without contacting registries."""
import os
from pathlib import Path
import subprocess
import sys
import tempfile

root = Path(__file__).resolve().parents[1]
with tempfile.TemporaryDirectory() as folder:
    temp = Path(folder)
    calls = temp / "calls"
    env = dict(os.environ, PATH=f"{temp}:{os.environ['PATH']}", CALLS=str(calls))
    npm = temp / "npm"
    npm.write_text("""#!/bin/sh
case "$1" in
  --version) echo "${NPM_VERSION:-11.5.1}";;
  pack) echo '[{"name":"shared-tsserver","version":"1.2.3","integrity":"sha512-match","filename":"fixture.tgz"}]';;
  view)
    case "$STATE" in
      match) echo '"sha512-match"';;
      mismatch) echo '"sha512-other"';;
      missing) echo '{"error":{"code":"E404"}}'; exit 1;;
      *) exit 1;;
    esac;;
  publish) echo npm >> "$CALLS";;
  *) exit 2;;
esac
""")
    gh = temp / "gh"
    gh.write_text("""#!/bin/sh
case "$2" in
  view) test "$STATE" != missing;;
  download)
    printf '%s' "$STATE" > "$5/file";;
  create) echo gh >> "$CALLS";;
  *) exit 2;;
esac
""")
    for stub in (npm, gh):
        stub.chmod(0o755)
    assets = temp / "assets"
    assets.mkdir()
    (assets / "file").write_text("match")

    def check(args, state, success, **extra):
        result = subprocess.run(args, env=dict(env, STATE=state, **extra), capture_output=True)
        assert (result.returncode == 0) == success, (args, state, result)
        assert not calls.exists()

    commands = {
        "npm": [sys.executable, root / "scripts/npm-publish.py", temp / "packages"],
        "gh": ["sh", root / "scripts/github-release.sh", "v1.2.3", assets],
    }
    for name, args in commands.items():
        check(args, "match", True)
        check(args, "mismatch", False)
        subprocess.run(args, env=dict(env, STATE="missing"), check=True)
        assert calls.read_text() == f"{name}\n"
        calls.unlink()
    check(commands["npm"], "missing", False, NPM_VERSION="11.5.0")
