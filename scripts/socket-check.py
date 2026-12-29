"""Exercise release sockets and compare one configured project with upstream LSP."""
import contextlib
import ctypes
import gzip
import hashlib
import json
import os
from pathlib import Path
import platform
import shutil
import socket
import stat
import struct
import subprocess
import sys
import tempfile
import time

class RPC:
    def __init__(self, reader, writer, lsp=False):
        self.reader, self.writer, self.lsp, self.seq = reader, writer, lsp, 0

    def send(self, **message):
        body = json.dumps(dict(jsonrpc="2.0", **message)).encode()
        frame = f"Content-Length: {len(body)}\r\n\r\n".encode() + body if self.lsp else body + b"\n"
        self.writer.write(frame)
        self.writer.flush()

    def receive(self):
        line = self.reader.readline()
        if not line:
            raise EOFError("server closed")
        if not self.lsp:
            return json.loads(line)
        size = None
        while line.strip():
            if line.lower().startswith(b"content-length:"):
                size = int(line.split(b":")[1])
            line = self.reader.readline()
        return json.loads(self.reader.read(size))

    def call(self, method, params, expect_error=False):
        self.seq += 1
        id = str(self.seq)
        self.send(id=id, method=method, params=params)
        while True:
            reply = self.receive()
            if reply.get("id") == id:
                if expect_error:
                    assert "error" in reply, reply
                    return reply["error"]
                assert "error" not in reply, reply
                return reply["result"]
            if "id" in reply and "method" in reply:
                result = [{} for _ in reply["params"]["items"]] if reply["method"] == "workspace/configuration" else None
                self.send(id=reply["id"], result=result)

def peer_uid(conn):
    if sys.platform == "darwin":
        uid, gid = ctypes.c_uint(), ctypes.c_uint()
        getpeereid = ctypes.CDLL(None, use_errno=True).getpeereid
        if getpeereid(conn.fileno(), ctypes.byref(uid), ctypes.byref(gid)):
            raise OSError(ctypes.get_errno(), "getpeereid")
        return uid.value
    credentials = conn.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, struct.calcsize("3i"))
    return struct.unpack("3i", credentials)[1]

@contextlib.contextmanager
def connect(path, protocol=1):
    with socket.socket(socket.AF_UNIX) as conn:
        conn.settimeout(60)
        end = time.monotonic() + 8
        while True:
            try:
                for directory in (path.parent, path.parent.parent):
                    info = directory.lstat()
                    assert stat.S_ISDIR(info.st_mode) and stat.S_IMODE(info.st_mode) == 0o700 and info.st_uid == os.geteuid()
                info = path.lstat()
                assert stat.S_ISSOCK(info.st_mode) and info.st_uid == os.geteuid()
                conn.connect(str(path))
                assert peer_uid(conn) == os.geteuid()
                break
            except (FileNotFoundError, ConnectionRefusedError):
                if time.monotonic() > end:
                    raise
                time.sleep(.05)
        with conn.makefile("rb") as reader, conn.makefile("wb") as writer:
            rpc = RPC(reader, writer)
            rpc.call("hello", {"version": protocol}, expect_error=protocol != 1)
            yield rpc

@contextlib.contextmanager
def child(args, **kwargs):
    with subprocess.Popen(args, **kwargs) as process:
        try:
            yield process
        finally:
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()

def native_asset(assets, home):
    manifest = json.loads((assets/"latest.json").read_text())
    cpu = {"x86_64": "x64", "arm64": "arm64", "aarch64": "arm64"}[platform.machine()]
    spec = manifest["files"][f"{platform.system().lower()}-{cpu}"]
    blob = (assets/spec["name"]).read_bytes()
    assert len(blob) == spec["size"] and hashlib.sha256(blob).hexdigest() == spec["sha256"]
    target = home/"shared-tsserver"
    target.write_bytes(gzip.decompress(blob))
    target.chmod(0o755)
    if sys.platform == "darwin":
        subprocess.run(["codesign", "--verify", "--strict", target], check=True)
    identity = json.loads(subprocess.check_output([target, "version", "--json"], env=dict(os.environ, HOME=str(home))))
    assert not (home/".shared-tsserver").exists()
    assert identity == dict(name="shared-tsserver", version=manifest["version"],
                            protocol=manifest["protocol"], typescript=identity["typescript"])
    return target

def compare(rpc, official, checkout, commit):
    view = rpc.call("openView", dict(gitDir=str(checkout/".git"), commit=commit, checkout=str(checkout)))["viewId"]
    source = checkout/"src.ts"
    text = source.read_text()
    uri = source.as_uri()
    with child([official, "--lsp", "--stdio"], stdin=subprocess.PIPE, stdout=subprocess.PIPE) as process:
        server = RPC(process.stdout, process.stdin, True)
        server.call("initialize", dict(rootUri=checkout.as_uri(), processId=None, capabilities={"textDocument":{"hover":{"contentFormat":["markdown"]}}}))
        server.send(method="initialized", params={})
        server.send(method="textDocument/didOpen", params={"textDocument":dict(uri=uri, languageId="typescript", version=1, text=text)})
        lines = text.splitlines()
        for word, line, character in (
                ("item", 1, lines[1].index("item")),
                ("answer", 1, lines[1].index("answer")),
                ("twice", 1, lines[1].index("twice")),
                ("destructured item", 0, lines[0].rindex("item"))):
            position = dict(line=line, character=character)
            params = dict(textDocument=dict(uri=uri), position=position)
            for method in ("hover", "definition", "references"):
                spec = dict(viewId=view, path="src.ts", position=position, config="tsconfig.json")
                if method == "references":
                    params["context"] = dict(includeDeclaration=False)
                    spec.update(config="tsconfig.json", pageSize=1)
                want = server.call("textDocument/"+method, params)
                got = rpc.call(method, spec)
                if method == "references":
                    locations = got["items"]
                    assert not got["incomplete"]
                    while got["nextCursor"]:
                        spec["cursor"] = got["nextCursor"]
                        got = rpc.call(method, spec)
                        locations.extend(got["items"])
                    got = locations
                normalize = lambda v, root: json.dumps(v, sort_keys=True).replace(root, "file://ROOT")
                if method == "references":
                    assert sorted(normalize(v, checkout.as_uri()) for v in want or []) == sorted(
                        normalize(v, "file:///__tsd__/root") for v in got), (method, word, want, got)
                else:
                    assert normalize(want, checkout.as_uri()) == normalize(got, "file:///__tsd__/root"), (method, word, want, got)
    rpc.call("closeView", dict(viewId=view))

def main():
    selected = Path(sys.argv[1]).resolve()
    official = Path(sys.argv[2]).resolve()
    with tempfile.TemporaryDirectory(prefix=".tsd-", dir=Path.home()) as tmp:
        home = Path(tmp)
        env = dict(os.environ, HOME=tmp)
        binary = native_asset(selected, home) if selected.is_dir() else selected
        copy = home/"global-shared-tsserver"
        shutil.copy2(Path(sys.argv[3]) if len(sys.argv) > 3 else binary, copy)
        checkout = home/"repo"
        checkout.mkdir()
        (checkout/"node_modules").mkdir()
        (checkout/"tsconfig.json").write_text('{"files":["src.ts","other.ts"],"compilerOptions":{"strict":true}}')
        (checkout/"src.ts").write_text('export function twice({item}: {item: number}) { return item * 2 }\nexport const answer = twice({item:3});\n')
        (checkout/"other.ts").write_text('import {twice} from "./src"; export const other = twice({item:4});\n')
        git = lambda *args: subprocess.check_output(["git","-C",checkout,"-c","user.name=Fixture","-c","user.email=fixture@example.invalid",*args], env=dict(env,GIT_CONFIG_NOSYSTEM="1",GIT_CONFIG_GLOBAL="/dev/null"), text=True).strip()
        git("init", "-q")
        git("add", ".")
        git("commit", "-qm", "Public synthetic test fixture")
        commit = git("rev-parse", "HEAD")
        address = home/".shared-tsserver/run/server.sock"
        with child([binary,"serve"],env=env) as one, child([copy,"serve"],env=env) as two:
            with connect(address, protocol=2):
                pass
            deadline = time.monotonic()+5
            while one.poll() is None and two.poll() is None and time.monotonic() < deadline:
                time.sleep(.05)
            assert sorted(p.poll() is None for p in (one,two)) == [False, True]
            with connect(address) as rpc:
                compare(rpc, official, checkout, commit)
            with connect(address):
                pass
        # Stop only the handles created above, then test stale socket recovery.
        with child([copy,"serve"],env=env), connect(address):
            pass
        print("socket startup, coalescing, incompatible hello, reconnect, restart, and compiler comparison passed")

if __name__ == "__main__":
    main()
