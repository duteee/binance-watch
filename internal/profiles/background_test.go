package profiles

import "testing"

func TestBackgroundOptInSurvivesRestart(t *testing.T) {
	t.Setenv("BT_MASTER_KEY", "")
	root := t.TempDir()
	r := testRegistry(t, root, "paper")
	p, err := r.Create("后台", "paper", 100, "", "")
	if err != nil {
		t.Fatal(err)
	}
	// A schema from before account scheduling has no background preferences.
	if _, err := r.db.Exec("DROP TABLE profile_background"); err != nil {
		t.Fatal(err)
	}
	r, err = Open(r.db, root, "demo")
	if err != nil {
		t.Fatal(err)
	}
	all, err := r.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range all {
		if a.Background {
			t.Fatal("implicit opt-in")
		}
	}
	for _, id := range []string{p.ID, "default-live"} {
		if err := r.SetBackground(id, true); err != nil {
			t.Fatal(err)
		}
	}
	r, err = Open(r.db, root, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if id, err := r.Selected(); err != nil || id != "default-paper" {
		t.Fatal("background changed active selection", id, err)
	}
	for _, id := range []string{p.ID, "default-live"} {
		if q, err := r.Get(id); err != nil || !q.Background {
			t.Fatal("preference lost", err)
		}
		if err := r.Archive(id); err == nil {
			t.Fatal("archived background account")
		}
	}
	if err := r.SetBackground(p.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := r.Archive(p.ID); err != nil {
		t.Fatal(err)
	}
	if r.SetBackground(p.ID, true) == nil || r.SetBackground("../other", true) == nil {
		t.Fatal("enabled invalid profile")
	}
	if _, err := r.db.Exec("INSERT INTO profile_background VALUES(?)", p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(r.db, root, "paper"); err == nil {
		t.Fatal("restored archived background account")
	}
}

func TestLegacyStartupWithoutAccountRegistry(t *testing.T) {
	root := t.TempDir()
	db := testDatabase(t, root)
	t.Setenv("BT_MASTER_KEY", "unavailable")
	if err := RecordLegacyStartup(db); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BT_MASTER_KEY", "")
	r, err := Open(db, root, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if mode, err := r.StartupMode(); err != nil || mode != "legacy" {
		t.Fatal(mode, err)
	}
	if id, err := r.Selected(); err != nil || id != "default-demo" {
		t.Fatal(id, err)
	}
}

func TestStartupTransactionRollback(t *testing.T) {
	t.Setenv("BT_MASTER_KEY", "")
	r := testRegistry(t, t.TempDir(), "paper")
	if err := r.CommitStartup("default-paper", "paper"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec(`CREATE TRIGGER fail_startup BEFORE INSERT ON startup_mode
		BEGIN SELECT RAISE(ABORT,'offline'); END`); err != nil {
		t.Fatal(err)
	}
	if err := r.CommitStartup("default-demo", "demo"); err == nil {
		t.Fatal("expected failed startup")
	}
	if err := RecordLegacyStartup(r.db); err == nil {
		t.Fatal("ignored failure to record legacy startup")
	}
	if id, err := r.Selected(); err != nil || id != "default-paper" {
		t.Fatal(id, err)
	}
	if mode, err := r.StartupMode(); err != nil || mode != "paper" {
		t.Fatal(mode, err)
	}
}
