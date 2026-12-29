//go:build darwin || linux

package main

import (
	"bytes"
	"compress/zlib"
	"crypto/sha1"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/format/idxfile"
	"github.com/go-git/go-git/v5/plumbing/format/packfile"
)

func TestPackIndexByteBudget(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "objects", "pack")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for i := range 129 {
		if err := os.WriteFile(filepath.Join(dir, string(rune('가'+i))), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeIndex := func(digit string, size int64) {
		t.Helper()
		f, err := os.Create(filepath.Join(dir, "pack-"+digit+"000000000000000000000000000000000000000.idx"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := f.Truncate(size); err != nil {
			t.Fatal(err)
		}
	}
	writeIndex("1", maxPackIndexBytes/2)
	writeIndex("2", maxPackIndexBytes/2)
	if _, err := packGeneration(root, ""); err != nil {
		t.Fatal(err)
	}
	writeIndex("2", maxPackIndexBytes/2+1)
	if _, err := packGeneration(root, ""); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("excess index bytes: %v", err)
	}
}

func TestDeltaDepthAcrossReopenedPack(t *testing.T) {
	dir := t.TempDir()
	const size = 32768
	var pack bytes.Buffer
	pack.WriteString("PACK")
	pack.Write(binary.BigEndian.AppendUint32(nil, 2))
	pack.Write(binary.BigEndian.AppendUint32(nil, 33))
	var ids []plumbing.Hash
	body := make([]byte, size)
	write := func(payload []byte) {
		w := zlib.NewWriter(&pack)
		if _, err := w.Write(payload); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	// An FSObject is returned for each blob because its contents exceed 16 KiB.
	for i := range 33 {
		if i == 0 {
			pack.Write([]byte{0xb0, 0x80, 0x10}) // Plain blob of 32768 bytes.
			write(body)
		} else {
			delta := binary.AppendUvarint(nil, size)
			delta = binary.AppendUvarint(delta, size)
			delta = append(delta, 1, byte(i), 0xb1, 1, 0xff, 0x7f) // Replace byte zero and copy the rest.
			pack.WriteByte(0x70 | byte(len(delta)))                // REF_DELTA.
			pack.Write(ids[i-1][:])
			write(delta)
		}
		body[0] = byte(i)
		h := plumbing.NewHasher(plumbing.BlobObject, size)
		h.Write(body)
		ids = append(ids, h.Sum())
	}
	sum := sha1.Sum(pack.Bytes())
	pack.Write(sum[:])
	file := filepath.Join(dir, "chain.pack")
	if err := os.WriteFile(file, pack.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "index-pack", file)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("index-pack: %v: %s", err, out)
	}
	idx := &idxfile.MemoryIndex{}
	indexFile, err := os.Open(filepath.Join(dir, "chain.idx"))
	if err != nil {
		t.Fatal(err)
	}
	defer indexFile.Close()
	if err := idxfile.NewDecoder(indexFile).Decode(idx); err != nil {
		t.Fatal(err)
	}
	root, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	// Use an allowed pack path so lazy readers can open the fixture a second time.
	name := "objects/pack/pack-1111111111111111111111111111111111111111.pack"
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(file, filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	disk := gitDisk{root}
	f, err := disk.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	p := packfile.NewPackfileWithCache(idx, disk, f, cache.NewObjectLRU(1), maxFile)
	for i, id := range ids {
		// Prime type lookups without decoding content. The final read then
		// exercises depth across independently opened lazy pack readers.
		obj, err := p.Get(id)
		if err != nil {
			t.Fatalf("lookup %d: %v", i, err)
		}
		if i < 31 {
			continue
		}
		r, err := obj.Reader()
		if i == 32 && err != nil {
			return
		}
		if err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
		data, err := io.ReadAll(r)
		r.Close()
		if i == 32 || err != nil || len(data) != size || data[0] != byte(i) {
			t.Fatalf("unexpected chain %d: %d bytes, %v", i, len(data), err)
		}
	}
}
