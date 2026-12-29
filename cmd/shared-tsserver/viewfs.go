package main

import (
	"errors"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/microsoft/TypeScript/tsc/internal/bundled"
	"github.com/microsoft/TypeScript/tsc/internal/tspath"
	"github.com/microsoft/TypeScript/tsc/internal/vfs"
	"github.com/microsoft/TypeScript/tsc/internal/vfs/wrapvfs"
	"github.com/zeebo/xxh3"
)

const mount = "/__tsd__/root"

var lockfiles = []string{"pnpm-lock.yaml", "yarn.lock", "package-lock.json", "npm-shrinkwrap.json", "bun.lock", "bun.lockb"}
var errPackages = errors.New("packages differ from this commit's lock file")

func pathOK(p string) bool {
	if strings.ContainsAny(p, "\\:\x00") {
		return false
	}
	for part := range strings.SplitSeq(p, "/") {
		if part == "" || part == "." || part == ".." || strings.EqualFold(part, ".git") {
			return false
		}
	}
	return true
}
func packagePath(p string) bool {
	return p == "node_modules" || strings.HasPrefix(p, "node_modules/") ||
		strings.HasSuffix(p, "/node_modules") || strings.Contains(p, "/node_modules/")
}
func viewURI(p string) string { return (&url.URL{Scheme: "file", Path: mount + "/" + p}).String() }

type viewFS struct {
	git        *gitObjects
	tree       *gitTree
	donor      *os.File
	donorNames []string
	guard      *contentGuard
	seen       map[xxh3.Uint128]struct{}
	collision  atomic.Bool
	unreadable atomic.Bool
}
type contentEntry struct {
	text string
	refs int
}
type contentGuard struct {
	mu      sync.Mutex
	entries map[xxh3.Uint128]contentEntry
}

func (v *viewFS) canonical(hash xxh3.Uint128, text string) (string, bool) {
	g := v.guard
	g.mu.Lock()
	defer g.mu.Unlock()
	e, found := g.entries[hash]
	if found && e.text != text {
		v.collision.Store(true)
		return "", false
	}
	if found {
		text = e.text
	}
	if _, known := v.seen[hash]; !known {
		v.seen[hash] = struct{}{}
		g.entries[hash] = contentEntry{text: text, refs: e.refs + 1}
	}
	return text, true
}

func (v *viewFS) close() {
	v.guard.mu.Lock()
	defer v.guard.mu.Unlock()
	for hash := range v.seen {
		entry := v.guard.entries[hash]
		entry.refs--
		if entry.refs == 0 {
			delete(v.guard.entries, hash)
		} else {
			v.guard.entries[hash] = entry
		}
	}
	_ = v.donor.Close()
}

func (v *viewFS) mounted() vfs.FS {
	base := bundled.WrapFS(v)
	mounted := wrapvfs.Wrap(base, wrapvfs.Replacements{
		ReadFile: func(p tspath.RootedFilePath) (string, bool) {
			s, ok := base.ReadFile(p)
			if !ok {
				return "", false
			}
			// Upstream hashes bytes returned by the VFS. Compare them before a snapshot
			// can use its hash-only key, and reuse the verified string while views own it.
			return v.canonical(xxh3.HashString128(s), s)
		},
	})
	return &workspaceFS{FS: mounted, view: v}
}

func relLogical(p string) (string, bool) {
	if p == mount {
		return "", true
	}
	r, ok := strings.CutPrefix(p, mount+"/")
	return r, ok && pathOK(r)
}

func (v *viewFS) rewrite(link, target, name string, donor bool) (string, bool) {
	if path.IsAbs(target) {
		if !donor {
			return "", false
		}
		found := false
		for _, base := range v.donorNames {
			if rel, ok := strings.CutPrefix(filepath.ToSlash(target), base+"/"); ok {
				target, found = rel, true
				break
			}
		}
		if !found {
			return "", false
		}
	} else {
		target = path.Join(path.Dir(link), target)
	}
	suffix := strings.TrimPrefix(name[len(link):], "/")
	target = path.Join(target, suffix)
	if target == "." {
		return "", true
	}
	return target, pathOK(target)
}

// resolve walks committed links in the tree and follows donor package links
// using directory handles. Workspace targets return to the committed tree.
func (v *viewFS) resolve(r string) (string, *os.File, bool) {
	for range 24 {
		if r == "" {
			return r, nil, true
		}
		if !pathOK(r) {
			return "", nil, false
		}
		if packagePath(r) {
			f, link, err := walkDisk(v.donor, r)
			if err != nil {
				return "", nil, false
			}
			if f != nil {
				return r, f, true
			}
			before, target, _ := strings.Cut(link, "\x00")
			next, ok := v.rewrite(before, target, r, true)
			if !ok {
				return "", nil, false
			}
			r = next
			continue
		}
		link := ""
		end := 0
		for part := range strings.SplitSeq(r, "/") {
			end += len(part)
			if v.tree.files[r[:end]].Mode == filemode.Symlink {
				link = r[:end]
				break
			}
			end++
		}
		if link == "" {
			return r, nil, true
		}
		target, ok := v.readGit(v.tree.files[link])
		if !ok {
			return "", nil, false
		}
		r, ok = v.rewrite(link, target, r, false)
		if !ok {
			return "", nil, false
		}
	}
	return "", nil, false
}

func (v *viewFS) CaseSensitivity() tspath.CaseSensitivity               { return tspath.CaseSensitive }
func (v *viewFS) WriteFile(tspath.RootedFilePath, string) error         { return fs.ErrPermission }
func (v *viewFS) AppendFile(tspath.RootedFilePath, string) error        { return fs.ErrPermission }
func (v *viewFS) Remove(tspath.RootedPath) error                        { return fs.ErrPermission }
func (v *viewFS) Chtimes(tspath.RootedPath, time.Time, time.Time) error { return fs.ErrPermission }

func (v *viewFS) ReadFile(p tspath.RootedFilePath) (string, bool) {
	r, ok := relLogical(p.AsString())
	if !ok {
		return "", false
	}
	return v.read(r)
}
func (v *viewFS) read(r string) (string, bool) {
	r, f, ok := v.resolve(r)
	if !ok {
		return "", false
	}
	if f != nil {
		defer f.Close()
		return readRegular(f)
	}
	e, ok := v.tree.files[r]
	if !ok {
		return "", false
	}
	return v.readGit(e)
}
func (v *viewFS) readGit(e object.TreeEntry) (string, bool) {
	text, ok := v.git.read(e)
	if !ok {
		v.unreadable.Store(true)
	}
	return text, ok
}

func (v *viewFS) invalid() bool {
	return v.collision.Load() || v.unreadable.Load()
}

func readRegular(f *os.File) (string, bool) {
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxFile {
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	return string(b), err == nil && len(b) <= maxFile
}
func (v *viewFS) Stat(p tspath.RootedPath) vfs.FileInfo {
	r, ok := relLogical(p.AsString())
	if !ok {
		return nil
	}
	r, f, ok := v.resolve(r)
	if !ok {
		return nil
	}
	if f != nil {
		defer f.Close()
		info, _ := f.Stat()
		return info
	}
	if _, ok := v.tree.dirs[r]; ok {
		return treeInfo{path.Base(r), fs.ModeDir | 0555}
	}
	if _, ok := v.tree.files[r]; ok {
		return treeInfo{path.Base(r), 0444}
	}
	return nil
}
func (v *viewFS) FileExists(p tspath.RootedFilePath) bool {
	if mode, ok := v.packageMode(p.AsString()); ok {
		return mode.IsRegular()
	}
	info := v.Stat(p.AsPath())
	return info != nil && info.Mode().IsRegular()
}
func (v *viewFS) DirectoryExists(p tspath.RootedDirectoryPath) bool {
	if mode, ok := v.packageMode(p.AsString()); ok {
		return mode.IsDir()
	}
	info := v.Stat(p.AsPath())
	return info != nil && info.IsDir()
}
func (v *viewFS) packageMode(p string) (os.FileMode, bool) {
	if r, ok := relLogical(p); ok && packagePath(r) {
		return modeWithoutLinks(v.donor, r)
	}
	return 0, false
}
func (v *viewFS) Realpath(p tspath.RootedPath) tspath.RootedPath {
	r, ok := relLogical(p.AsString())
	if !ok {
		return p
	}
	if packagePath(r) {
		if _, handled := modeWithoutLinks(v.donor, r); handled {
			return p
		}
	}
	r, f, ok := v.resolve(r)
	if f != nil {
		f.Close()
	}
	if !ok {
		return p
	}
	return tspath.RootedPathFromAbsolute(path.Join(mount, r))
}
func (v *viewFS) GetAccessibleEntries(p tspath.RootedDirectoryPath) vfs.Entries {
	r, ok := relLogical(p.AsString())
	if !ok {
		return vfs.Entries{}
	}
	r, f, ok := v.resolve(r)
	if !ok {
		return vfs.Entries{}
	}
	var entries vfs.Entries
	add := func(name string, dir, link bool) {
		if dir {
			entries.Directories = append(entries.Directories, name)
		} else {
			entries.Files = append(entries.Files, name)
		}
		if link {
			if entries.Symlinks == nil {
				entries.Symlinks = map[string]struct{}{}
			}
			entries.Symlinks[name] = struct{}{}
		}
	}
	follow := func(name string) {
		if info := v.Stat(tspath.RootedPathFromAbsolute(path.Join(mount, r, name))); info != nil {
			add(name, info.IsDir(), true)
		}
	}
	if f != nil {
		defer f.Close()
		list, _ := f.ReadDir(-1)
		for _, e := range list {
			if e.Type()&fs.ModeSymlink != 0 {
				follow(e.Name())
			} else if e.IsDir() || e.Type().IsRegular() {
				add(e.Name(), e.IsDir(), false)
			}
		}
	} else if list, found := v.tree.dirs[r]; found {
		for _, e := range list {
			if e.Name == "node_modules" {
				continue
			}
			if e.Mode == filemode.Symlink {
				follow(e.Name)
			} else {
				add(e.Name, e.Mode == filemode.Dir, false)
			}
		}
		if v.DirectoryExists(tspath.RootedDirectoryPathFromAbsolute(path.Join(mount, r, "node_modules"))) {
			add("node_modules", true, false)
		}
	}
	slices.Sort(entries.Files)
	slices.Sort(entries.Directories)
	return entries
}

type treeInfo struct {
	name string
	mode fs.FileMode
}

func (i treeInfo) Name() string      { return i.name }
func (treeInfo) Size() int64         { return 0 }
func (i treeInfo) Mode() fs.FileMode { return i.mode }
func (treeInfo) ModTime() time.Time  { return time.Time{} }
func (i treeInfo) IsDir() bool       { return i.mode.IsDir() }
func (treeInfo) Sys() any            { return nil }

func (v *viewFS) checkPackages() error {
	var mismatch error
	for _, name := range lockfiles {
		committed, exists := v.tree.files[name]
		if exists && committed.Mode == filemode.Symlink {
			mismatch = errPackages
			continue
		}
		f, target, err := walkDisk(v.donor, name)
		if !exists && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if !exists || err != nil || target != "" {
			if f != nil {
				f.Close()
			}
			mismatch = errPackages
			continue
		}
		got, ok := readRegular(f)
		f.Close()
		want, loaded := v.readGit(committed)
		if !loaded {
			return fs.ErrInvalid
		}
		if !ok || got != want {
			mismatch = errPackages
			continue
		}
	}
	f, target, err := walkDisk(v.donor, "node_modules")
	if err != nil || target != "" {
		return errors.New("installed node_modules unavailable")
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.IsDir() {
		return errors.New("installed node_modules unavailable")
	}
	return mismatch
}

func openDonor(name string) (*os.File, []string, error) {
	if !filepath.IsAbs(name) {
		return nil, nil, fs.ErrInvalid
	}
	absolute, err := filepath.EvalSymlinks(name)
	if err != nil {
		return nil, nil, err
	}
	file, err := openDirectory(absolute)
	return file, []string{filepath.ToSlash(filepath.Clean(name)), filepath.ToSlash(absolute)}, err
}
