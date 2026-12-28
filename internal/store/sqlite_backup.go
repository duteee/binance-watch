package store

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func verifyImage(path string) error {
	db, err := openConnection(path, imageReader)
	if err != nil {
		return err
	}
	defer db.Close()
	return validateDatabase(db)
}

func backupFile(root, kind string) (*os.File, error) {
	dir := filepath.Join(root, "backups")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return os.CreateTemp(dir, kind+"-"+time.Now().UTC().Format("20060102T150405Z")+"-*.sqlite3")
}

// Backup creates one verified, standalone file, including the latest committed
// WAL pages. It never copies or truncates the live database's WAL directly.
func (db *Database) Backup() (string, error) {
	if err := db.sql.Ping(); err != nil {
		return "", err
	}
	// A separate reader sees committed WAL pages without occupying the only
	// trading connection for the duration of a large backup.
	source, err := openConnection(filepath.Join(db.root, databaseName), backupReader)
	if err != nil {
		return "", err
	}
	defer source.Close()
	f, err := backupFile(db.root, "trader")
	if err != nil {
		return "", err
	}
	path := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(path)
		}
	}()
	if err = f.Close(); err != nil {
		return "", err
	}
	if _, err = source.Exec("VACUUM INTO ?", path); err != nil {
		return "", err
	}
	f, err = os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		return "", err
	}
	if err = errors.Join(f.Sync(), f.Close()); err != nil {
		return "", err
	}
	if err = verifyImage(path); err != nil {
		return "", fmt.Errorf("备份校验失败: %w", err)
	}
	ok = true
	return path, nil
}

// BackupDaily publishes at most one automatic backup per UTC day. Caller runs
// it only after the account and strategy registries have completed initialization.
func (db *Database) BackupDaily() error { return db.backupDailyAt(time.Now().UTC()) }

const dailyBackupsKept = 7

func (db *Database) backupDailyAt(now time.Time) error {
	db.dailyMu.Lock()
	defer db.dailyMu.Unlock()
	day := now.UTC().Format(time.DateOnly)
	dir := filepath.Join(db.root, "backups")
	dest := filepath.Join(dir, "daily-"+day+".sqlite3")
	err := standalone(dest)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err = checkSidecars(dest); err != nil {
			return err
		}
		path, err := db.Backup()
		if err != nil {
			return err
		}
		if err = os.Rename(path, dest); err != nil {
			return err
		}
	case err != nil:
		return err
	case db.dailyPath == dest:
		return nil
	default:
		// Do not overwrite a damaged or unrelated file, nor prune older
		// images before verifying the current day's backup after restart.
		if err = verifyImage(dest); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(dir) // sorted by filename, hence by UTC date
	if err != nil {
		return err
	}
	var images []string
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasPrefix(name, "daily-") || !strings.HasSuffix(name, ".sqlite3") {
			continue
		}
		date := strings.TrimSuffix(strings.TrimPrefix(name, "daily-"), ".sqlite3")
		if _, e := time.Parse(time.DateOnly, date); e == nil && date <= day {
			images = append(images, filepath.Join(dir, name))
		}
	}
	for len(images) > dailyBackupsKept {
		path := images[0]
		images = images[1:]
		// Limit retention to this application's own verified automatic files.
		if standalone(path) != nil || verifyImage(path) != nil {
			continue
		}
		if err = os.Remove(path); err != nil {
			return err
		}
	}
	db.dailyPath = dest
	return nil
}

// copyImage owns dst. The source must be a closed, standalone file.
func copyImage(dst *os.File, path string) error {
	src, err := os.Open(path)
	if err != nil {
		_ = dst.Close()
		return err
	}
	_, err = io.Copy(dst, src)
	return errors.Join(err, src.Close(), dst.Sync(), dst.Close())
}

func standalone(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("数据库须为普通文件")
	}
	return checkSidecars(path)
}

func checkSidecars(path string) error {
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return err
			}
			return errors.New("数据库含活动或未合并的日志，请先正常关闭服务并核对账本")
		}
	}
	return nil
}

// RestoreSQLite is an offline operation. It must run before the service takes
// its usual writer lock. Keep the displaced file for recovery, even if corrupt.
// Never roll back exchange execution by replaying the restored intents.
func RestoreSQLite(root, backup string) error {
	if root == "" || backup == "" {
		return errors.New("请指定账本目录和备份文件")
	}
	lock, err := LockWriter(root)
	if err != nil {
		return err
	}
	defer lock.Close()
	root, err = filepath.Abs(root)
	if err != nil {
		return err
	}
	if err = standalone(backup); err != nil {
		return err
	}
	path := filepath.Join(root, databaseName)
	staged, err := os.CreateTemp(root, ".restore-*.sqlite3")
	if err != nil {
		return err
	}
	defer os.Remove(staged.Name())
	if err = copyImage(staged, backup); err != nil {
		return err
	}
	if err = verifyImage(staged.Name()); err != nil {
		return fmt.Errorf("备份无效，保留原账本: %w", err)
	}
	if err = standalone(path); err == nil {
		retain, err := backupFile(root, "before-restore")
		if err != nil {
			return err
		}
		if err = copyImage(retain, path); err != nil {
			_ = os.Remove(retain.Name())
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	} else if err = checkSidecars(path); err != nil {
		return err
	}
	return os.Rename(staged.Name(), path)
}
