//go:build !windows

package profiles

import (
	"bytes"
	"os"
)

// On systems without DPAPI the file belongs to the service user only.
func privateMode(mode os.FileMode) bool     { return mode.Perm()&0077 == 0 }
func protect(master []byte) ([]byte, error) { return bytes.Clone(master), nil }
func unprotect(raw []byte) ([]byte, error)  { return bytes.Clone(raw), nil }
