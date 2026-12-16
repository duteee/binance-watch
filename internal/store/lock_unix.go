//go:build linux || darwin || freebsd || openbsd || netbsd

package store

import (
	"golang.org/x/sys/unix"
	"os"
)

func exclusive(f *os.File) error { return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) }
