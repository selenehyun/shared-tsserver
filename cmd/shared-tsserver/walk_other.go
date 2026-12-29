//go:build !darwin

package main

import "os"

func openWithoutLinks(*os.File, string) (*os.File, error, bool) {
	return nil, nil, false
}

func modeWithoutLinks(*os.File, string) (os.FileMode, bool) { return 0, false }
