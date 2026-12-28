package strategyx

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"binance-trader/internal/config"
	_ "modernc.org/sqlite"
)

func openStrategyDB(t *testing.T, root string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(root, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err = db.Exec("PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON"); err != nil {
		t.Fatal(err)
	}
	return db
}

func openLibrary(t *testing.T, db *sql.DB, dir, id string) *SQLiteStore {
	t.Helper()
	s, err := NewSQLiteStore(db, dir, id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func requireDefinition(t *testing.T, s *SQLiteStore, id string, version int, enabled bool) *Strategy {
	t.Helper()
	def, err := s.Get(id)
	if err != nil || def.Version != version || def.Enabled != enabled {
		t.Fatalf("unexpected definition %+v, %v", def, err)
	}
	return def
}

func TestSwitchRevisionMigratesAndStaysAccountLocal(t *testing.T) {
	root := t.TempDir()
	db := openStrategyDB(t, root)
	s := openLibrary(t, db, root, "A")
	def := DefaultStrategy(config.Default())
	def.Enabled = true
	if err := s.Create(def); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("ALTER TABLE strategy_instances DROP COLUMN switch_revision"); err != nil {
		t.Fatal(err)
	}
	a := openLibrary(t, db, root, "A")
	b := openLibrary(t, db, root, "B")
	original := requireDefinition(t, a, def.ID, def.Version, true)
	if original.SwitchRevision != 0 {
		t.Fatal("migration invalidated existing orders")
	}
	toggled := *original
	for _, enabled := range []bool{false, true, true} {
		toggled.Enabled = enabled
		if err := a.UpdateVersion(&toggled); err != nil {
			t.Fatal(err)
		}
	}
	if got := requireDefinition(t, a, def.ID, def.Version, true); got.SwitchRevision != 2 || toggled.SwitchRevision != 2 {
		t.Fatal("wrong revision after restart and no-op", got.SwitchRevision)
	}
	if err := a.UpdateDraft(original, &original.Enabled); !errors.Is(err, ErrActivationConflict) {
		t.Fatal("stale draft survived a stop/start", err)
	}
	other := requireDefinition(t, b, def.ID, def.Version, false)
	if other.SwitchRevision != 0 {
		t.Fatal("another account inherited the switch revision")
	}
	toggled.Name += " edited"
	if err := a.UpdateVersion(&toggled); err != nil || toggled.SwitchRevision != 0 || toggled.Version != def.Version+1 {
		t.Fatal("new shared version inherited a local switch revision", err)
	}
}

func TestSQLiteLibraryMigratesOnlyOnceWithOriginalAccount(t *testing.T) {
	root := t.TempDir()
	db := openStrategyDB(t, root)
	dir := filepath.Join(root, "策略定义")
	fs, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	src := DefaultStrategy(config.Default())
	src.Version = 9
	src.Enabled = true
	src.CreatedAt = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	src.UpdatedAt = src.CreatedAt.Add(time.Hour)
	raw, err := json.MarshalIndent(src, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := fs.path(src.ID)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	a := openLibrary(t, db, dir, "default-demo")
	got := requireDefinition(t, a, src.ID, 9, true)
	if !got.CreatedAt.Equal(src.CreatedAt) || !got.UpdatedAt.Equal(src.UpdatedAt) {
		t.Fatal("lost legacy timestamps")
	}
	if original, err := os.ReadFile(path); err != nil || !bytes.Equal(original, raw) {
		t.Fatal("legacy file modified", err)
	}
	if empty, err := a.EmptyHistory(); err != nil || empty {
		t.Fatal("migration allowed seeding", err)
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openStrategyDB(t, root)
	b := openLibrary(t, db, dir, "default-live")
	requireDefinition(t, b, src.ID, 9, false)
	a = openLibrary(t, db, dir, "default-demo")
	requireDefinition(t, a, src.ID, 9, true)
	if versions, err := a.Versions(src.ID); err != nil || len(versions) != 1 {
		t.Fatal(len(versions), err)
	}
}

func TestSQLiteLibraryVersionAndEnablementIsolation(t *testing.T) {
	root := t.TempDir()
	db := openStrategyDB(t, root)
	dir := filepath.Join(root, "absent")
	a := openLibrary(t, db, dir, "a")
	if empty, err := a.EmptyHistory(); err != nil || !empty {
		t.Fatal(err)
	}
	def := DefaultStrategy(config.Default())
	def.Enabled = true
	if err := a.Create(def); err != nil {
		t.Fatal(err)
	}
	if err := a.Create(def); !errors.Is(err, os.ErrExist) {
		t.Fatal("duplicate accepted", err)
	}
	b := openLibrary(t, db, dir, "b")
	first := requireDefinition(t, a, def.ID, 1, true)
	second := requireDefinition(t, b, def.ID, 1, false)
	second.Enabled = true
	if err := b.Save(second); err != nil {
		t.Fatal(err)
	}
	requireDefinition(t, a, def.ID, 1, true)
	requireDefinition(t, b, def.ID, 1, true)
	first.Enabled = false
	if err := a.Save(first); err != nil {
		t.Fatal(err)
	}
	requireDefinition(t, a, def.ID, 1, false)
	requireDefinition(t, b, def.ID, 1, true)
	first.Name = "新规则"
	first.Enabled = true
	if err := a.Save(first); !errors.Is(err, ErrStrategyInUse) {
		t.Fatal("editing another account's running strategy", err)
	}
	if err := a.Delete(def.ID); !errors.Is(err, ErrStrategyInUse) {
		t.Fatal("deleting another account's running strategy", err)
	}
	if err := b.Save(second); err != nil { // a repeated toggle, including lost-response retries
		t.Fatal(err)
	}
	requireDefinition(t, a, def.ID, 1, false)
	requireDefinition(t, b, def.ID, 1, true)
	if versions, err := b.Versions(def.ID); err != nil || len(versions) != 1 {
		t.Fatal("rejected change or repeated toggle created a version", versions, err)
	}
	second.Enabled = false
	if err := b.Save(second); err != nil {
		t.Fatal(err)
	}
	if err := a.Save(first); err != nil {
		t.Fatal(err)
	}
	current := requireDefinition(t, a, def.ID, 2, true)
	if !current.CreatedAt.Equal(def.CreatedAt) {
		t.Fatal("creation date changed")
	}
	requireDefinition(t, b, def.ID, 2, false)
	second.Enabled = true
	if err := b.Save(second); !errors.Is(err, ErrStrategyVersionConflict) {
		t.Fatal("stale revision overwrote current version")
	}
	versions, err := b.Versions(def.ID)
	if err != nil || len(versions) != 2 || versions[0].Version != 2 || versions[0].Enabled || versions[1].Enabled || versions[1].Name != def.Name {
		t.Fatal(versions, err)
	}
	if err := a.DeleteVersion(def.ID, 1); !errors.Is(err, ErrStrategyVersionConflict) {
		t.Fatal("stale deletion removed a newer revision", err)
	}
	if err := b.DeleteVersion(def.ID, 2); !errors.Is(err, ErrStrategyInUse) {
		t.Fatal("versioned deletion bypassed active account protection", err)
	}
	if err := a.Delete(def.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Get(def.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("shared deletion not visible", err)
	}
	if all, err := a.List(); err != nil || len(all) != 0 {
		t.Fatal(all, err)
	}
	if err := b.Save(current); err == nil {
		t.Fatal("stale edit resurrected deleted definition")
	}
	a = openLibrary(t, db, dir, "a")
	if empty, err := a.EmptyHistory(); err != nil || empty {
		t.Fatal("would reseed deleted definition", err)
	}
	if err := b.Create(def); err != nil || def.Version != 3 {
		t.Fatal("reused historical ID/version", err)
	}
	requireDefinition(t, a, def.ID, 3, false)
	if err := a.DeleteVersion(def.ID, 2); !errors.Is(err, ErrStrategyVersionConflict) {
		t.Fatal("stale deletion removed a recreated strategy", err)
	}
	if all, err := a.Versions(def.ID); err != nil || len(all) != 3 {
		t.Fatal(err)
	}
}

func TestSQLiteLibraryInactiveHistoryDoesNotActivateNewDefinitions(t *testing.T) {
	root := t.TempDir()
	db := openStrategyDB(t, root)
	if counts, err := EnabledCounts(db); err != nil || len(counts) != 0 {
		t.Fatal("empty installation counts", counts, err)
	}
	dir := filepath.Join(root, "defs")
	live := openLibrary(t, db, dir, "default-live")
	paper := openLibrary(t, db, dir, "default-paper")
	def := DefaultStrategy(config.Default())
	def.Enabled = true
	if err := live.UpdateVersion(def); !errors.Is(err, ErrStrategyVersionConflict) {
		t.Fatal("stale PUT created an active strategy", err)
	}
	if err := live.Create(def); err != nil {
		t.Fatal(err)
	}
	old := requireDefinition(t, live, def.ID, 1, true)
	def.Name += " v2"
	def.Enabled = false
	if err := live.UpdateVersion(def); err != nil {
		t.Fatal(err)
	}
	// This historical flag must never be interpreted as an account-wide default.
	if versions, err := live.Versions(def.ID); err != nil || len(versions) != 2 || !versions[1].Enabled {
		t.Fatal("missing immutable history", versions, err)
	}
	if counts, err := EnabledCounts(db); err != nil || len(counts) != 0 {
		t.Fatal("historical flags counted", counts, err)
	}
	change := requireDefinition(t, paper, def.ID, 2, false)
	change.Name += " v3"
	change.Enabled = true
	if err := paper.UpdateVersion(change); err != nil {
		t.Fatal(err)
	}
	if err := live.UpdateVersion(old); !errors.Is(err, ErrStrategyVersionConflict) {
		t.Fatal("stale live activation succeeded", err)
	}
	live = openLibrary(t, db, dir, "default-live")
	requireDefinition(t, live, def.ID, 3, false)
	if counts, err := EnabledCounts(db); err != nil || counts["default-paper"] != 1 || counts["default-live"] != 0 {
		t.Fatal("bad live counts", counts, err)
	}
	if err := paper.DeleteVersion(def.ID, 3); err != nil {
		t.Fatal(err)
	}
	if counts, err := EnabledCounts(db); err != nil || len(counts) != 0 {
		t.Fatal("deleted definition counted", counts, err)
	}
}

func TestSQLiteLibraryOnlyArchivedProfilesAreIgnored(t *testing.T) {
	root := t.TempDir()
	db := openStrategyDB(t, root)
	if _, err := db.Exec(`CREATE TABLE profiles (id TEXT PRIMARY KEY, archived INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	a := openLibrary(t, db, root, "acct-live")
	b := openLibrary(t, db, root, "default-paper")
	def := DefaultStrategy(config.Default())
	def.Enabled = true
	if err := a.Create(def); err != nil {
		t.Fatal(err)
	}
	if err := b.Delete(def.ID); !errors.Is(err, ErrStrategyInUse) {
		t.Fatal("unknown account incorrectly ignored", err)
	}
	if _, err := db.Exec(`INSERT INTO profiles VALUES('acct-live',0)`); err != nil {
		t.Fatal(err)
	}
	if err := b.Delete(def.ID); !errors.Is(err, ErrStrategyInUse) {
		t.Fatal("active account incorrectly ignored", err)
	}
	if _, err := db.Exec("UPDATE profiles SET archived=1"); err != nil {
		t.Fatal(err)
	}
	if err := b.Delete(def.ID); err != nil {
		t.Fatal("historical archived account locked shared definition", err)
	}
}

func TestSQLiteLibraryConcurrentActivationAndSharedWrite(t *testing.T) {
	for _, action := range []string{"edit", "delete"} {
		t.Run(action, func(t *testing.T) {
			root := t.TempDir()
			db := openStrategyDB(t, root)
			paper := openLibrary(t, db, root, "default-paper")
			live := openLibrary(t, db, root, "default-live")
			def := DefaultStrategy(config.Default())
			def.Enabled = false
			if err := paper.Create(def); err != nil {
				t.Fatal(err)
			}
			running := requireDefinition(t, live, def.ID, 1, false)
			running.Enabled = true
			def.Name += " updated"
			start := make(chan struct{})
			activation, write := make(chan error, 1), make(chan error, 1)
			go func() {
				<-start
				activation <- live.UpdateVersion(running)
			}()
			go func() {
				<-start
				if action == "edit" {
					write <- paper.UpdateVersion(def)
				} else {
					write <- paper.DeleteVersion(def.ID, 1)
				}
			}()
			close(start)
			a, w := <-activation, <-write
			switch {
			case a == nil && errors.Is(w, ErrStrategyInUse):
				requireDefinition(t, live, def.ID, 1, true)
			case w == nil && errors.Is(a, ErrStrategyVersionConflict):
				if action == "edit" {
					requireDefinition(t, live, def.ID, 2, false)
				} else if _, err := live.Get(def.ID); !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
			default:
				t.Fatal("activation and shared write did not serialize", a, w)
			}
		})
	}
}

func TestSQLiteLibraryRollbackAndRetry(t *testing.T) {
	root := t.TempDir()
	db := openStrategyDB(t, root)
	dir := filepath.Join(root, "legacy")
	fs, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	def := DefaultStrategy(config.Default())
	if err := fs.Create(def); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(fs.path(def.ID))
	if err != nil {
		t.Fatal(err)
	}
	bad := fs.path("zz-fail")
	for _, raw := range [][]byte{[]byte("{"), []byte(`{"id":"bad","name":"bad","timeframe":"broken"}`), original} {
		if err := os.WriteFile(bad, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := NewSQLiteStore(db, dir, "demo"); err == nil {
			t.Fatal("partial import accepted")
		}
		var n int
		if err := db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='strategy_versions'").Scan(&n); err != nil || n != 0 {
			t.Fatal("did not roll back", n, err)
		}
		if after, err := os.ReadFile(bad); err != nil || !bytes.Equal(after, raw) {
			t.Fatal("overwrote malformed definition")
		}
	}
	repaired := DefaultStrategy(config.Default())
	repaired.ID = "zz-fail"
	repaired.Version = 0
	raw, err := json.Marshal(repaired)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bad, raw, 0600); err != nil {
		t.Fatal(err)
	}
	s := openLibrary(t, db, dir, "demo")
	if all, err := s.List(); err != nil || len(all) != 2 {
		t.Fatal("retry failed", err)
	}
	requireDefinition(t, s, repaired.ID, 0, false)
	if _, err := db.Exec("DELETE FROM strategy_import"); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSQLiteStore(db, dir, "demo"); err == nil {
		t.Fatal("silent reimport after marker corruption")
	}
}

func TestSQLiteStrategyWriteAtomicity(t *testing.T) {
	root := t.TempDir()
	db := openStrategyDB(t, root)
	s := openLibrary(t, db, filepath.Join(root, "empty"), "a")
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- s.Create(DefaultStrategy(config.Default())) }()
	}
	a, b := <-results, <-results
	if b == nil {
		a, b = b, a
	}
	if a != nil || !errors.Is(b, os.ErrExist) {
		t.Fatal(a, b)
	}
	def := requireDefinition(t, s, DefaultStrategyID, 1, false)
	def.Timeframe = "1w"
	def.Enabled = true
	if err := s.Save(def); err == nil {
		t.Fatal("weekly scans accepted")
	}
	def.Enabled = false
	if _, err := db.Exec(`CREATE TRIGGER reject_instance BEFORE INSERT ON strategy_instances
	    BEGIN SELECT raise(ABORT,'offline'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(def); err == nil || def.Version != 1 {
		t.Fatal("unexpected partial update")
	}
	if got := requireDefinition(t, s, def.ID, 1, false); got.Timeframe == "1w" {
		t.Fatal("head advanced without account instance")
	}
	if all, err := s.Versions(def.ID); err != nil || len(all) != 1 {
		t.Fatal(err)
	}
}
