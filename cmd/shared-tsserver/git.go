package main

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/packfile"
	"github.com/go-git/go-git/v5/plumbing/object"

	gitfs "github.com/go-git/go-git/v5/storage/filesystem"
)

const maxFile = packfile.SharedTSServerObjectLimit
const maxPackIndexBytes = 64 << 20
const maxTreeEntries = 500_000

var commitID = regexp.MustCompile(`^[0-9a-f]{40}$`)
var objectPath = regexp.MustCompile(`^objects(?:/[0-9a-f]{2}/[0-9a-f]{38}|/pack(?:/pack-[0-9a-f]{40}\.(?:pack|idx))?)$`)

type gitDisk struct{ root *os.File }
type gitFile struct {
	*os.File
	name string
}

func (f gitFile) Name() string { return f.name }

func (gitFile) Lock() error   { return fs.ErrPermission }
func (gitFile) Unlock() error { return fs.ErrPermission }

func (d gitDisk) open(name string) (*os.File, error) {
	name = filepath.ToSlash(name)
	if !objectPath.MatchString(name) {
		return nil, fs.ErrNotExist
	}
	file, target, err := walkDisk(d.root, name)
	if target != "" {
		return nil, fs.ErrPermission
	}
	return file, err
}
func (d gitDisk) Open(name string) (billy.File, error) {
	file, err := d.open(name)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(name, ".idx") {
		info, err := file.Stat()
		if err != nil || info.Size() < 0 || info.Size() > maxPackIndexBytes {
			file.Close()
			return nil, fs.ErrInvalid
		}
	}
	return gitFile{file, name}, nil
}
func (d gitDisk) OpenFile(name string, flag int, _ os.FileMode) (billy.File, error) {
	if flag != os.O_RDONLY {
		return nil, fs.ErrPermission
	}
	return d.Open(name)
}
func (d gitDisk) Stat(name string) (os.FileInfo, error) {
	f, err := d.open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}
func (d gitDisk) Lstat(name string) (os.FileInfo, error) { return d.Stat(name) }
func (d gitDisk) ReadDir(name string) ([]os.FileInfo, error) {
	f, err := d.open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var entries []os.FileInfo
	var indexBytes int64
	for {
		batch, err := f.Readdir(128)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		for _, entry := range batch {
			if !entry.Mode().IsRegular() || !objectPath.MatchString("objects/pack/"+entry.Name()) {
				continue
			}
			if strings.HasSuffix(entry.Name(), ".idx") {
				if entry.Size() < 0 || entry.Size() > maxPackIndexBytes-indexBytes {
					return nil, fs.ErrInvalid
				}
				indexBytes += entry.Size()
			}
			entries = append(entries, entry)
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}
	slices.SortFunc(entries, func(a, b os.FileInfo) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, nil
}
func (d gitDisk) Root() string                              { return d.root.Name() }
func (gitDisk) Join(parts ...string) string                 { return filepath.Join(parts...) }
func (gitDisk) Create(string) (billy.File, error)           { return nil, fs.ErrPermission }
func (gitDisk) TempFile(string, string) (billy.File, error) { return nil, fs.ErrPermission }
func (gitDisk) Chroot(string) (billy.Filesystem, error)     { return nil, fs.ErrPermission }
func (gitDisk) MkdirAll(string, os.FileMode) error          { return fs.ErrPermission }
func (gitDisk) Rename(string, string) error                 { return fs.ErrPermission }
func (gitDisk) Remove(string) error                         { return fs.ErrPermission }
func (gitDisk) Symlink(string, string) error                { return fs.ErrPermission }
func (gitDisk) Readlink(string) (string, error)             { return "", fs.ErrPermission }

func walkDisk(root *os.File, name string) (*os.File, string, error) {
	if !pathOK(name) {
		return nil, "", fs.ErrInvalid
	}
	if f, err, handled := openWithoutLinks(root, name); handled {
		return f, "", err
	}
	parts := strings.Split(name, "/")
	dir := root
	for i, part := range parts {
		f, link, err := openStep(dir, part, i < len(parts)-1)
		if dir != root {
			dir.Close()
		}
		if err != nil {
			return nil, "", err
		}
		if link != "" {
			return nil, strings.Join(parts[:i+1], "/") + "\x00" + link, nil
		}
		dir = f
	}
	return dir, "", nil
}

type gitObjects struct {
	mu       sync.Mutex
	disk     *os.File
	store    *commitStore
	borrowed *gitObjects
	refs     int
	refresh  func() (*gitObjects, func())
}

func (s *gitObjects) close() {
	_ = s.store.Close()
	_ = s.disk.Close()
	if s.borrowed != nil {
		s.borrowed.close()
	}
}

type commitStore struct {
	*gitfs.Storage
	borrowed *commitStore
}

func (s *commitStore) EncodedObject(kind plumbing.ObjectType, hash plumbing.Hash) (plumbing.EncodedObject, error) {
	size, err := s.Storage.EncodedObjectSize(hash)
	if errors.Is(err, plumbing.ErrObjectNotFound) && s.borrowed != nil {
		return s.borrowed.EncodedObject(kind, hash)
	}
	if err != nil {
		return nil, err
	}
	if size < 0 || size > maxFile {
		return nil, fs.ErrInvalid
	}
	return s.Storage.EncodedObject(kind, hash)
}

// A new pack set gets its own storage generation. Open views retain theirs.
func packGeneration(common, alternate string) (string, error) {
	var key strings.Builder
	for _, root := range []string{common, alternate} {
		key.WriteString(root)
		key.WriteByte(0)
		if root == "" {
			continue
		}
		f, err := openDirectory(root)
		if err != nil {
			return "", err
		}
		entries, err := (gitDisk{f}).ReadDir("objects/pack")
		f.Close()
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		for _, entry := range entries {
			if objectPath.MatchString("objects/pack/" + entry.Name()) {
				key.WriteString(entry.Name())
				key.WriteByte(0)
			}
		}
		key.WriteByte(0)
	}
	return key.String(), nil
}

func commonGitDir(dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", fs.ErrInvalid
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	root, err := openDirectory(real)
	if err != nil {
		return "", err
	}
	defer root.Close()
	f, target, err := walkDisk(root, "commondir")
	if errors.Is(err, fs.ErrNotExist) {
		return real, nil
	}
	if err != nil || target != "" {
		return "", fs.ErrPermission
	}
	defer f.Close()
	text, err := io.ReadAll(io.LimitReader(f, 32))
	if err != nil || strings.TrimSpace(string(text)) != "../.." || filepath.Base(filepath.Dir(real)) != "worktrees" {
		return "", fs.ErrPermission
	}
	return filepath.Dir(filepath.Dir(real)), nil
}

func newGitObjects(dir string, alternate ...string) (*gitObjects, error) {
	disk, err := openDirectory(dir)
	if err != nil {
		return nil, err
	}
	obj := &gitObjects{disk: disk}
	obj.store = &commitStore{Storage: gitfs.NewStorageWithOptions(gitDisk{disk}, cache.NewObjectLRU(24<<20), gitfs.Options{
		LargeObjectThreshold: maxFile, KeepDescriptors: true, MaxOpenDescriptors: 12,
	})}
	if len(alternate) > 0 && alternate[0] != "" {
		borrowed, err := newGitObjects(alternate[0])
		if err != nil {
			obj.close()
			return nil, err
		}
		obj.borrowed = borrowed
		obj.store.borrowed = borrowed.store
	}
	return obj, nil
}

type gitTree struct {
	files map[string]object.TreeEntry
	dirs  map[string][]object.TreeEntry
}

func (g *gitObjects) tree(sha string) (*gitTree, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	commit, err := object.GetCommit(g.store, plumbing.NewHash(sha))
	if err != nil {
		return nil, err
	}
	t := &gitTree{files: map[string]object.TreeEntry{}, dirs: map[string][]object.TreeEntry{}}
	budget := maxTreeEntries
	if err := g.addTree(t, commit.TreeHash, "", 0, &budget); err != nil {
		return nil, err
	}
	return t, nil
}

func (g *gitObjects) addTree(t *gitTree, hash plumbing.Hash, dir string, depth int, budget *int) error {
	if depth > 80 {
		return fs.ErrInvalid
	}
	obj, err := g.store.EncodedObject(plumbing.TreeObject, hash)
	if err != nil {
		return err
	}
	f, err := obj.Reader()
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReader(io.LimitReader(f, maxFile+1))
	t.dirs[dir] = nil
	seen := map[string]bool{}
	for {
		if _, err := r.Peek(1); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		if *budget == 0 {
			return fs.ErrInvalid
		}
		*budget--
		rawMode, err := r.ReadSlice(' ')
		if err != nil || len(rawMode) > 8 {
			return fs.ErrInvalid
		}
		mode, err := filemode.New(string(rawMode[:len(rawMode)-1]))
		if err != nil {
			return err
		}
		rawName, err := r.ReadSlice(0)
		if err != nil {
			return err
		}
		base := string(rawName[:len(rawName)-1])
		if !pathOK(base) || strings.Contains(base, "/") || seen[base] {
			return fs.ErrInvalid
		}
		seen[base] = true
		e := object.TreeEntry{Name: base, Mode: mode}
		if _, err := io.ReadFull(r, e.Hash[:]); err != nil {
			return err
		}
		name := base
		if dir != "" {
			name = dir + "/" + base
		}
		switch mode {
		case filemode.Dir:
			if err := g.addTree(t, e.Hash, name, depth+1, budget); err != nil {
				return err
			}
		case filemode.Regular, filemode.Deprecated, filemode.Executable, filemode.Symlink:
			t.files[name] = e
		default:
			continue
		}
		t.dirs[dir] = append(t.dirs[dir], e)
	}
}

func (g *gitObjects) read(e object.TreeEntry) (string, bool) {
	if text, ok := g.readBlob(e); ok {
		return text, true
	}
	if g.refresh == nil {
		return "", false
	}
	// A repack can unlink an old pack. Retry only the same object ID.
	fresh, done := g.refresh()
	if fresh == nil {
		return "", false
	}
	defer done()
	return fresh.readBlob(e)
}

func (g *gitObjects) readBlob(e object.TreeEntry) (string, bool) {
	// Lookup owns the storage scanner. The returned object's reader uses
	// its own stream and the shared, synchronized object and offset caches.
	g.mu.Lock()
	blob, err := object.GetBlob(g.store, e.Hash)
	g.mu.Unlock()
	if err != nil || blob.Size < 0 || blob.Size > maxFile {
		return "", false
	}
	f, err := blob.Reader()
	if err != nil {
		return "", false
	}
	defer f.Close()
	data := make([]byte, int(blob.Size)+1)
	n, err := io.ReadFull(f, data)
	if (err != io.EOF && err != io.ErrUnexpectedEOF) || int64(n) != blob.Size {
		return "", false
	}
	return string(data[:n]), true
}

func openDirectory(name string) (*os.File, error) {
	root, err := os.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Open(".")
}
