"""Generate the mandatory guard for the pinned go-git pack decoder."""
import json
import re
import shutil
import subprocess
import tempfile
from pathlib import Path

def prepare():
    module = "github.com/go-git/go-git/v5"
    version = re.search(r"^\s*" + re.escape(module) + r" (v\S+)$", Path("go.mod").read_text(), re.M)[1]
    dest = Path(".tooling/go-git")
    # Go forbids overlays of the module cache. Copy the verified pin first.
    metadata = json.loads(subprocess.check_output(["go", "mod", "download", "-json", module + "@" + version]))
    source = Path(metadata["Dir"])
    original = source / "plumbing/format/packfile/packfile.go"
    code = original.read_text()
    def replace(old, new):
        nonlocal code
        if code.count(old) != 1:
            raise SystemExit(f"Pack guard anchor changed: {old}")
        code = code.replace(old, new, 1)

    replace('import (\n', 'import (\n "bufio"\n "encoding/binary"\n')
    replace('const smallObjectThreshold = 16 * 1024', 'const smallObjectThreshold = 16 * 1024\nconst SharedTSServerObjectLimit = 16 << 20')
    # Append fields so the upstream positional literal retains its ordering.
    replace('\tlargeObjectThreshold int64\n}', '\tlargeObjectThreshold int64\n depth int\n typeDepth int\n}')
    replace('\t\tlargeObjectThreshold,\n', '\t\tlargeObjectThreshold,\n 0, 0,\n')
    for method in ("SeekObjectHeader(offset)", "NextObjectHeader()"):
        anchor = f'h, err := p.s.{method}\n\tp.s.pendingObject = nil\n\treturn h, err'
        replace(anchor, anchor.replace('return h, err', '''if err != nil { return nil, err }
 if h.Length < 0 || h.Length > SharedTSServerObjectLimit { return nil, ErrInvalidObject }
 if h.Type == plumbing.REFDeltaObject || h.Type == plumbing.OFSDeltaObject {
   if _, err := p.boundedDeltaSize(); err != nil { return nil, err }
 }
 return h, nil'''))
    replace('func (p *Packfile) getObjectSize(h *ObjectHeader)', '''func (p *Packfile) boundedDeltaSize() (int64, error) {
 stream, err := asyncReader(p)
 if err != nil { return 0, err }
 defer stream.Close()
 r := bufio.NewReaderSize(stream, 32)
 source, err := binary.ReadUvarint(r)
 if err != nil || source > SharedTSServerObjectLimit { return 0, ErrInvalidObject }
 target, err := binary.ReadUvarint(r)
 if err != nil || target > SharedTSServerObjectLimit { return 0, ErrInvalidObject }
 return int64(target), nil
}

func (p *Packfile) getObjectSize(h *ObjectHeader)''')
    replace('''		buf := sync.GetBytesBuffer()
		defer sync.PutBytesBuffer(buf)

		if _, _, err := p.s.NextObject(buf); err != nil {
			return 0, err
		}

		return p.getDeltaObjectSize(buf)''', '\t\treturn p.boundedDeltaSize()')
    for method, field, result in (
        ('objectAtOffset(offset int64, hash plumbing.Hash) (plumbing.EncodedObject, error)', 'depth', 'nil'),
        ('getObjectType(h *ObjectHeader) (typ plumbing.ObjectType, err error)', 'typeDepth', 'plumbing.InvalidObject'),
    ):
        anchor = 'func (p *Packfile) ' + method + ' {'
        replace(anchor, anchor + f'''
 if p.{field} >= 32 {{ return {result}, ErrInvalidObject }}
 p.{field}++
 defer func() {{ p.{field}-- }}()
''')
    for call in ("ReaderFromDelta(base, deltaRC)", "ApplyDelta(obj, base, buf.Bytes())"):
        if code.count(call) != 2:
            raise SystemExit(f"Delta reader anchor changed: {call}")
        code = code.replace(call, call.replace("base", "atReadDepth(base, p.depth)"))
    code = "// Modified by shared-tsserver: bound inflated objects and delta depth.\n" + code
    rel = original.relative_to(source)
    def guarded(relative, before, after):
        original = (source / relative).read_text()
        if original.count(before) != 1:
            raise SystemExit(f"Object reader guard anchor changed: {relative}")
        return "// Modified by shared-tsserver: bound inflated Git reads.\n" + original.replace(before, after)

    files = {
        rel: code,
        Path("plumbing/format/packfile/scanner.go"): guarded(
            "plumbing/format/packfile/scanner.go",
            "sink := w\n\tif declaredSize >= 0 {\n\t\tsink = &boundedWriter{w: w, limit: declaredSize}\n\t}",
            "limit := int64(SharedTSServerObjectLimit)\n if declaredSize >= 0 { limit = min(limit, declaredSize) }\n sink := &boundedWriter{w: w, limit: limit}",
        ),
        Path("plumbing/format/objfile/reader.go"): guarded(
            "plumbing/format/objfile/reader.go",
            "value = append(value, buf[0])",
            "if len(value) == 20 { return nil, ErrHeader }\n value = append(value, buf[0])",
        ),
        Path("storage/filesystem/object.go"): guarded(
            "storage/filesystem/object.go", "_, err = io.CopyBuffer(w, r, buf)\n\tcopyBufferPool.Put(bufp)",
            "n, err := io.CopyBuffer(w, io.LimitReader(r, size+1), buf)\n copyBufferPool.Put(bufp)\n if err == nil && n != size { return nil, objfile.ErrHeader }",
        ),
    }
    relative = Path("plumbing/format/packfile/fsobject.go")
    fsobject = guarded(relative, "func (o *FSObject) Reader() (io.ReadCloser, error) {", """// Carry depth by value through deferred reads without mutating cached objects.
type depthObject struct {
 plumbing.EncodedObject
 depth int
}

func (o depthObject) Reader() (io.ReadCloser, error) {
 return o.EncodedObject.(*FSObject).readAtDepth(o.depth)
}

func atReadDepth(obj plumbing.EncodedObject, depth int) plumbing.EncodedObject {
 if _, ok := obj.(*FSObject); ok { return depthObject{obj, depth} }
 return obj
}

func (o *FSObject) Reader() (io.ReadCloser, error) {
 return o.readAtDepth(0)
}

func (o *FSObject) readAtDepth(depth int) (io.ReadCloser, error) {
 if depth >= 32 { return nil, ErrInvalidObject }""")
    for before, after in (
        ("reader, err := obj.Reader()", "reader, err := atReadDepth(obj, depth+1).Reader()"),
        ("p := NewPackfileWithCache(o.index, nil, f, o.cache, o.largeObjectThreshold)",
         "p := NewPackfileWithCache(o.index, nil, f, o.cache, o.largeObjectThreshold)\n p.depth = depth+1"),
    ):
        if fsobject.count(before) != 1:
            raise SystemExit(f"FSObject reader anchor changed: {before}")
        fsobject = fsobject.replace(before, after)
    files[relative] = fsobject
    if all((dest / name).is_file() and (dest / name).read_text() == contents for name, contents in files.items()):
        return
    with tempfile.TemporaryDirectory(dir=".tooling") as work:
        local = Path(work) / "go-git"
        shutil.copytree(source, local, copy_function=shutil.copyfile)
        for directory in [local, *(p for p in local.rglob("*") if p.is_dir())]:
            directory.chmod(0o755)
        for name, contents in files.items():
            (local / name).write_text(contents)
        if dest.exists():
            shutil.rmtree(dest)
        local.rename(dest)
