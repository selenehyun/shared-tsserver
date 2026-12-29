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
set -eu
case "$2" in
  view)
    case "$STATE" in
      missing) exit 1;;
      draft)
        test -f "$DRAFT/state"
        if [ "$#" -gt 3 ]; then
          printf '%s %s\\n' "$(cat "$DRAFT/state")" "$(find "$DRAFT/assets" -type f | wc -l | tr -d ' ')"
        fi;;
      *)
        if [ "$#" -gt 3 ]; then echo 'false 2'; fi;;
    esac;;
  download)
    if [ "$STATE" = draft ]; then
      cp "$DRAFT/assets/"* "$5/"
    else
      printf '%s' "$STATE" > "$5/file"
      printf '%s' second > "$5/another"
    fi;;
  create)
    if [ "$STATE" = draft ]; then
      cp "$4" "$5" "$DRAFT/assets/"
      echo true > "$DRAFT/state"
      exit 1 # The final publish failed, but the draft and uploads survived.
    fi
    echo gh >> "$CALLS";;
  upload)
    test "$(cat "$DRAFT/state")" = true
    test ! -e "$DRAFT/assets/${4##*/}"
    cp "$4" "$DRAFT/assets/"
    echo "upload ${4##*/}" >> "$CALLS";;
  edit)
    test "$4" = --draft=false && test "$5" = --latest && test "$6" = --verify-tag
    test "$(cat "$DRAFT/state")" = true
    echo false > "$DRAFT/state"
    echo edit >> "$CALLS";;
  *) exit 2;;
esac
""")
    for stub in (npm, gh):
        stub.chmod(0o755)
    assets = temp / "assets"
    assets.mkdir()
    (assets / "file").write_text("match")
    (assets / "another").write_text("second")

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

    draft = temp / "draft"
    stored = draft / "assets"
    stored.mkdir(parents=True)
    draft_env = dict(env, STATE="draft", DRAFT=str(draft))

    def run_draft():
        return subprocess.run(commands["gh"], env=draft_env, capture_output=True)

    assert run_draft().returncode != 0
    assert (draft / "state").read_text() == "true\n"
    assert run_draft().returncode == 0
    assert calls.exists() and calls.read_text() == "edit\n"
    assert (draft / "state").read_text() == "false\n"
    calls.unlink()

    (draft / "state").write_text("true\n")
    (stored / "another").unlink()
    (stored / "file").write_text("different")
    assert run_draft().returncode != 0
    assert not calls.exists()
    assert not (stored / "another").exists()

    (stored / "file").write_text("match")
    assert run_draft().returncode == 0
    assert calls.read_text() == "upload another\nedit\n"
    assert (draft / "state").read_text() == "false\n"
    calls.unlink()

    (draft / "state").write_text("true\n")
    for asset in stored.iterdir():
        asset.unlink()
    assert run_draft().returncode == 0
    assert calls.read_text() == "upload another\nupload file\nedit\n"
