//go:build !review_bundle

// Package frontend supplies the built UI to the isolated review command.
package frontend

import (
	"io/fs"
	"os"
)

func Dist() (fs.FS, error) {
	return os.DirFS("frontend/dist"), nil
}
