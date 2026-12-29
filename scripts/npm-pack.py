#!/usr/bin/env python3
"""Stage npm package directories from the exact GitHub release artifacts."""
import gzip
import hashlib
import json
from pathlib import Path
import re
import shutil
import sys

root = Path(__file__).resolve().parents[1]
assets, output = map(Path, sys.argv[1:])
manifest = json.loads((assets / "latest.json").read_text())
version = manifest["version"]
targets = [(system, arch) for system in ("darwin", "linux") for arch in ("arm64", "x64")]
assert re.fullmatch(r"(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)", version)
assert set(manifest["files"]) == {f"{system}-{arch}" for system, arch in targets}
output.mkdir()
dependencies = {}

def stage(name, files, **extra):
    directory = output / name
    (directory / "bin").mkdir(parents=True)
    data = dict(name=name, version=version, description="A local TypeScript language service for Git reviews",
                license="Apache-2.0", repository={"type": "git", "url": "git+https://github.com/selenehyun/shared-tsserver.git"},
                files=["bin", "NOTICE", *files], **extra)
    (directory / "package.json").write_text(json.dumps(data, indent=2) + "\n")
    for file in ("LICENSE", "NOTICE"):
        shutil.copyfile(root / file, directory / file)
    shutil.copyfile(root / "cmd/shared-tsserver/THIRD_PARTY_NOTICES.txt", directory / "THIRD_PARTY_NOTICES.txt")
    return directory

for system, arch in targets:
    key = f"{system}-{arch}"
    name = f"shared-tsserver-{key}"
    descriptor = manifest["files"][key]
    assert descriptor["name"] == f"{name}.gz"
    archive = (assets / descriptor["name"]).read_bytes()
    assert len(archive) == descriptor["size"] and hashlib.sha256(archive).hexdigest() == descriptor["sha256"], name
    directory = stage(name, ["THIRD_PARTY_NOTICES.txt"], os=[system], cpu=[arch])
    binary = directory / "bin/shared-tsserver"
    binary.write_bytes(gzip.decompress(archive))
    binary.chmod(0o755)
    dependencies[name] = version

main = stage("shared-tsserver", ["README.md", "docs/protocol.md", "cmd/shared-tsserver/THIRD_PARTY_NOTICES.txt"], bin={"shared-tsserver": "bin/shared-tsserver.cjs"},
             engines={"node": ">=22"}, optionalDependencies=dependencies)
(main / "docs").mkdir()
shutil.copyfile(root / "README.md", main / "README.md")
shutil.copyfile(root / "docs/protocol.md", main / "docs/protocol.md")
shutil.copy2(root / "npm/shared-tsserver.cjs", main / "bin/shared-tsserver.cjs")
notice = main / "cmd/shared-tsserver/THIRD_PARTY_NOTICES.txt"
notice.parent.mkdir(parents=True)
(main / "THIRD_PARTY_NOTICES.txt").rename(notice)
