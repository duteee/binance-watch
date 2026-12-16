package store

import (
	"path/filepath"
	"testing"
)

func TestSeparateLedgerWriters(t *testing.T) {
	d := t.TempDir()
	a, e := LockWriter(d)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	if other, e := LockWriter(d); e == nil {
		other.Close()
		t.Fatal("two writers")
	}
	b, e := LockWriter(filepath.Join(d, "pairs", "paper"))
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	if e = a.Close(); e != nil {
		t.Fatal(e)
	}
	a2, e := LockWriter(d)
	if e != nil {
		t.Fatal("failed to reopen", e)
	}
	defer a2.Close()
}
