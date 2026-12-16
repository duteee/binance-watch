package store

import (
	"fmt"
	"os"
	"path/filepath"
)

// LockWriter must be acquired before creating any journal readers/writers
// in a persistent trading directory. The lock follows the open handle, not
// the existence of the file, so it is released even after an abrupt exit.
func LockWriter(dir string) (*os.File, error) {
	if dir == "" {
		return nil, fmt.Errorf("未指定交易账本目录")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "account.lock"), os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	if err = exclusive(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("交易账本已由其他进程占用或无法加锁 %s: %w", dir, err)
	}
	return f, nil
}
