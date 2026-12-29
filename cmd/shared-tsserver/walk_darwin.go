package main

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// The caller has validated a relative path. The kernel rejects links at
// every component before the component-by-component resolver handles them.
func openWithoutLinks(root *os.File, path string) (*os.File, error, bool) {
	fd, err := unix.Openat(int(root.Fd()), path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW_ANY, 0)
	switch err {
	case nil:
		f, err := regularOrDirectory(fd, filepath.Join(root.Name(), path))
		return f, err, true
	case unix.ENOENT:
		return nil, err, true
	default:
		return nil, nil, false
	}
}

// Metadata probes can use the same kernel boundary without creating an fd.
func modeWithoutLinks(root *os.File, path string) (os.FileMode, bool) {
	// AT_SYMLINK_NOFOLLOW_ANY in Darwin's sys/fcntl.h.
	const noFollowAny = 0x0800
	var stat unix.Stat_t
	switch unix.Fstatat(int(root.Fd()), path, &stat, noFollowAny) {
	case nil:
		switch stat.Mode & unix.S_IFMT {
		case unix.S_IFREG:
			return 0, true
		case unix.S_IFDIR:
			return os.ModeDir, true
		case unix.S_IFLNK:
			return 0, false
		default:
			return os.ModeIrregular, true
		}
	case unix.ENOENT:
		return os.ModeIrregular, true
	default:
		return 0, false
	}
}
