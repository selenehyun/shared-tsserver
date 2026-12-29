//go:build !darwin && !linux

package main

import (
	"io/fs"
	"net"
	"os"
)

func openStep(*os.File, string, bool) (*os.File, string, error) { return nil, "", fs.ErrPermission }
func lockFile(string) (*os.File, error)                         { return nil, fs.ErrPermission }
func sameUser(*net.UnixConn) bool                               { return false }
func owns(fs.FileInfo) bool                                     { return false }
