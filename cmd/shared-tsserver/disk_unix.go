//go:build darwin || linux

package main

import (
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

func openStep(dir *os.File, name string, directory bool) (*os.File, string, error) {
	flags := unix.O_RDONLY | unix.O_NONBLOCK | unix.O_CLOEXEC | unix.O_NOFOLLOW
	if directory {
		flags |= unix.O_DIRECTORY
	}
	fd, err := unix.Openat(int(dir.Fd()), name, flags, 0)
	if err != nil {
		if err != unix.ELOOP && err != unix.ENOTDIR && err != unix.EMLINK {
			return nil, "", err
		}
		var buf [4096]byte
		if n, linkErr := unix.Readlinkat(int(dir.Fd()), name, buf[:]); linkErr == nil && n < len(buf) {
			return nil, string(buf[:n]), nil
		}
		return nil, "", err
	}
	if directory {
		return os.NewFile(uintptr(fd), filepath.Join(dir.Name(), name)), "", nil
	}
	file, err := regularOrDirectory(fd, filepath.Join(dir.Name(), name))
	return file, "", err
}

func regularOrDirectory(fd int, name string) (*os.File, error) {
	var info unix.Stat_t
	err := unix.Fstat(fd, &info)
	mode := info.Mode & unix.S_IFMT
	if err != nil || (mode != unix.S_IFREG && mode != unix.S_IFDIR) {
		unix.Close(fd)
		return nil, fs.ErrPermission
	}
	return os.NewFile(uintptr(fd), name), nil
}

func lockFile(dir string) (*os.File, error) {
	fd, err := unix.Open(filepath.Join(dir, "server.lock"), unix.O_CREAT|unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || int(st.Uid) != os.Geteuid() ||
		st.Mode&(unix.S_IFMT|07777) != unix.S_IFREG|0600 {
		unix.Close(fd)
		return nil, fs.ErrPermission
	}
	file := os.NewFile(uintptr(fd), "server.lock")
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func sameUser(conn *net.UnixConn) bool {
	raw, err := conn.SyscallConn()
	if err != nil {
		return false
	}
	var allowed bool
	if err := raw.Control(func(fd uintptr) { allowed = peerUID(int(fd)) == os.Geteuid() }); err != nil {
		return false
	}
	return allowed
}

func owns(info fs.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid()
}
