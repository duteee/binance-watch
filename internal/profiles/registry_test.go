package profiles

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	_ "modernc.org/sqlite"
)

const (
	exampleKey    = "fake-hmac-key-separate-profile-00000001"
	exampleSecret = "fake-hmac-secret-separate-profile-00001"
)

func testMaster(t *testing.T, marker byte) string {
	t.Helper()
	value := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{marker}, 32))
	t.Setenv("BT_MASTER_KEY", value)
	return value
}

func testDatabase(t *testing.T, root string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(root, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON"); err != nil {
		t.Fatal(err)
	}
	return db
}

func testRegistry(t *testing.T, root, mode string) *Registry {
	t.Helper()
	r, err := Open(testDatabase(t, root), root, mode)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestIdentityClaimIsExclusiveDurableAndScopedByMode(t *testing.T) {
	testMaster(t, 41)
	root := t.TempDir()
	r := testRegistry(t, root, "paper")
	custom, err := r.Create("independent key", "live", 0, exampleKey, exampleSecret)
	if err != nil {
		t.Fatal(err)
	}
	const uid int64 = 9007199254740993
	for _, id := range []string{"default-live", custom.ID} {
		if err := r.VerifyIdentity(id, "live", uid, false); err != nil {
			t.Fatal("read-only tests must not claim the identity", err)
		}
	}
	start := make(chan struct{})
	results := make(chan string, 2)
	for _, id := range []string{"default-live", custom.ID} {
		go func() {
			<-start
			if err := r.VerifyIdentity(id, "live", uid, true); err == nil {
				results <- id
			} else {
				if !errors.Is(err, errIdentity) {
					t.Errorf("unexpected identity error %v", err)
				}
				results <- ""
			}
		}()
	}
	close(start)
	first, second := <-results, <-results
	if (first == "") == (second == "") {
		t.Fatal("expected a single owner", first, second)
	}
	owner := first + second
	other := custom.ID
	if owner == other {
		other = "default-live"
	}
	again := testRegistry(t, root, "paper")
	if err := again.VerifyIdentity(owner, "live", uid, true); err != nil {
		t.Fatal("binding was not idempotent", err)
	}
	for _, claim := range []bool{false, true} {
		for _, tc := range []struct {
			id, mode string
			value    int64
		}{{other, "live", uid}, {owner, "live", uid + 1}, {owner, "demo", uid}, {other, "live", 0}, {"default-paper", "paper", uid}} {
			if err := again.VerifyIdentity(tc.id, tc.mode, tc.value, claim); !errors.Is(err, errIdentity) {
				t.Fatal("unexpected identity allowed", tc.id, tc.mode, err)
			}
		}
	}
	if err := again.VerifyIdentity("default-demo", "demo", uid, true); err != nil {
		t.Fatal("demo and live identities share a namespace", err)
	}
	if err := again.VerifyIdentity(other, "live", uid+1, true); err != nil {
		t.Fatal("a separate subaccount was blocked", err)
	}
	if err := again.Archive(custom.ID); err != nil {
		t.Fatal(err)
	}
	if err := again.VerifyIdentity(custom.ID, "live", uid, true); !errors.Is(err, errIdentity) {
		t.Fatal("archived identity accepted", err)
	}
}

func TestDefaultAndCustomSelectionSurviveRestart(t *testing.T) {
	t.Setenv("BT_MASTER_KEY", "")
	root := t.TempDir()
	r := testRegistry(t, root, "demo")
	all, err := r.List()
	if err != nil || len(all) != 3 {
		t.Fatal(all, err)
	}
	for _, p := range all {
		if !p.Default || p.ID != "default-"+p.Mode || p.Archived || p.Capital != 0 {
			t.Fatal(p)
		}
		if err := r.Archive(p.ID); err == nil {
			t.Fatal("archived default")
		}
		if k, s, err := r.Credentials(p.ID); err != nil || k != "" || s != "" {
			t.Fatal(err)
		}
	}
	p, err := r.Create("  交易 甲  ", "paper", 123.5, "", "")
	if err != nil || p.Name != "交易 甲" || p.Default || p.Archived || !validID.MatchString(p.ID) {
		t.Fatal(p, err)
	}
	if id, err := r.Selected(); err != nil || id != "default-demo" {
		t.Fatal(id, err)
	}
	if err := r.Select(p.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.Rename(p.ID, "新名称"); err != nil {
		t.Fatal(err)
	}
	if err := r.Archive(p.ID); err == nil {
		t.Fatal("archived selected profile")
	}
	if err := r.db.Close(); err != nil {
		t.Fatal(err)
	}
	r = testRegistry(t, root, "live")
	if id, err := r.Selected(); err != nil || id != p.ID {
		t.Fatal("startup reset selection", id, err)
	}
	if got, err := r.Get(p.ID); err != nil || got.Name != "新名称" || got.Capital != 123.5 {
		t.Fatal(got, err)
	}
	if err := r.Select("default-paper"); err != nil {
		t.Fatal(err)
	}
	if err := r.Archive(p.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := r.Get(p.ID); err != nil || !got.Archived {
		t.Fatal(got, err)
	}
	if r.Select(p.ID) == nil || r.Rename(p.ID, "已关闭") == nil {
		t.Fatal("modified archived profile")
	}
	if _, _, err := r.Credentials(p.ID); err == nil {
		t.Fatal("used archived account")
	}
	if _, err := os.Stat(r.keyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("paper-only installation wrote a master key", err)
	}
}

func TestEncryptedProfilesNoPlaintextOrKeyReuse(t *testing.T) {
	master := testMaster(t, 1)
	root := t.TempDir()
	r := testRegistry(t, root, "paper")
	p, err := r.Create("演练账户", "demo", 0, exampleKey, exampleSecret)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.CheckCredentials(exampleKey, "other"); !errors.Is(err, errDuplicate) {
		t.Fatal(err)
	}
	if err := r.CheckCredentials("other", exampleSecret); !errors.Is(err, errDuplicate) {
		t.Fatal(err)
	}
	if err := r.CheckCredentials("new", "unrelated"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Create("重复", "live", 10, exampleKey, "another"); !errors.Is(err, errDuplicate) {
		t.Fatal(err)
	}
	if _, err := r.Create("重复", "live", 10, "another", exampleSecret); !errors.Is(err, errDuplicate) {
		t.Fatal(err)
	}
	if err := r.Rename(p.ID, "Rename ok"); err != nil {
		t.Fatal(err)
	}
	if r.Rename(p.ID, exampleSecret) == nil {
		t.Fatal("exposed secret in a public profile name")
	}
	if _, err := r.Create(exampleKey, "paper", 10, "", ""); err == nil {
		t.Fatal("exposed key in another profile name")
	}
	all, err := r.List()
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	artifacts := [][]byte{payload}
	for _, name := range []string{"test.db", "test.db-wal"} {
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		artifacts = append(artifacts, raw)
	}
	for _, data := range artifacts {
		for _, private := range []string{exampleKey, exampleSecret, master} {
			if bytes.Contains(data, []byte(private)) {
				t.Fatal("plaintext in profile listing or SQLite storage")
			}
		}
	}
	if _, err := os.Stat(r.keyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unexpected key file", err)
	}
	if err := r.db.Close(); err != nil {
		t.Fatal(err)
	}
	r = testRegistry(t, root, "demo")
	if k, s, err := r.Credentials(p.ID); err != nil || k != exampleKey || s != exampleSecret {
		t.Fatal("unable to unlock", err)
	}
	if err := r.Archive(p.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Credentials(p.ID); err == nil {
		t.Fatal("used archived credential")
	}
	if _, err := r.Create("重用", "demo", 10, exampleKey, exampleSecret); !errors.Is(err, errDuplicate) {
		t.Fatal("reused archived credentials", err)
	}
}

func TestLocalMasterCanBeReopenedButNeverSilentlyReplaced(t *testing.T) {
	t.Setenv("BT_MASTER_KEY", "")
	root := t.TempDir()
	r := testRegistry(t, root, "paper")
	p, err := r.Create("演练", "demo", 0, exampleKey, exampleSecret)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(r.keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" && len(raw) <= 32 {
		t.Fatal("Windows user protection missing")
	}
	reopened, err := Open(r.db, root, "paper")
	if err != nil {
		t.Fatal(err)
	}
	if k, s, err := reopened.Credentials(p.ID); err != nil || k != exampleKey || s != exampleSecret {
		t.Fatal("local key unavailable", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(r.keyPath, 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(r.db, root, "paper"); err == nil {
			t.Fatal("world-readable key accepted")
		}
		if err := os.Chmod(r.keyPath, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(r.keyPath, r.keyPath+".saved"); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(r.db, root, "paper"); err == nil {
		t.Fatal("missing master accepted")
	}
	if _, err := os.Stat(r.keyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing master replaced")
	}
	if err := os.WriteFile(r.keyPath, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(r.db, root, "paper"); err == nil {
		t.Fatal("invalid master accepted")
	}
	if got, err := os.ReadFile(r.keyPath); err != nil || string(got) != "invalid" {
		t.Fatal("invalid master replaced")
	}
}

func TestMissingAndMismatchedCredentialsBlockStartup(t *testing.T) {
	master := testMaster(t, 2)
	root := t.TempDir()
	r := testRegistry(t, root, "paper")
	p, err := r.Create("演练", "demo", 12, exampleKey, exampleSecret)
	if err != nil {
		t.Fatal(err)
	}
	testMaster(t, 3)
	if _, err := Open(r.db, root, "paper"); !errors.Is(err, errUnlock) {
		t.Fatal("wrong key accepted", err)
	}
	t.Setenv("BT_MASTER_KEY", "")
	if _, err := Open(r.db, root, "paper"); !errors.Is(err, errMaster) {
		t.Fatal("missing environment key accepted", err)
	}
	t.Setenv("BT_MASTER_KEY", "invalid")
	if _, err := Open(r.db, root, "paper"); err == nil {
		t.Fatal("invalid key accepted")
	}
	t.Setenv("BT_MASTER_KEY", master)
	for _, statement := range []string{
		"UPDATE profiles SET mode='live' WHERE id=?",
		"UPDATE profiles SET mode='demo',key_tag=zeroblob(32) WHERE id=?",
		"UPDATE profiles SET credentials=zeroblob(1) WHERE id=?",
	} {
		if _, err := r.db.Exec(statement, p.ID); err != nil {
			t.Fatal(err)
		}
		if k, s, err := r.Credentials(p.ID); err == nil || k != "" || s != "" {
			t.Fatal("tampered account unlocked")
		}
		if _, err := Open(r.db, root, "paper"); err == nil {
			t.Fatal("tampered registry accepted")
		}
	}
}

func TestValidationAndOrphanSelection(t *testing.T) {
	testMaster(t, 4)
	root := t.TempDir()
	r := testRegistry(t, root, "paper")
	for _, bad := range []struct {
		name, mode  string
		capital     float64
		key, secret string
	}{
		{"p", "unknown", 1, "", ""},
		{"\t", "paper", 1, "", ""},
		{"x\ny", "paper", 1, "", ""},
		{strings.Repeat("中", 65), "paper", 1, "", ""},
		{"p", "paper", 0, "", ""},
		{"p", "paper", math.Inf(1), "", ""},
		{"p", "paper", math.NaN(), "", ""},
		{"p", "paper", 1, "fake", "fake"},
		{"p", "demo", 1, "", ""},
		{"p", "live", 1, "demo", "demo"},
		{"p", "demo", 1, "key\r\n", "secret"},
		{"p", "live", 1, "key", strings.Repeat("z", 513)},
	} {
		if _, err := r.Create(bad.name, bad.mode, bad.capital, bad.key, bad.secret); err == nil {
			t.Fatal("invalid creation accepted")
		}
	}
	if err := r.Rename("default-live", "Shared"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Create("shared", "paper", 1, "", ""); err == nil {
		t.Fatal("duplicate profile name accepted")
	}
	for _, id := range []string{"", "../other", "default-paper' OR 1=1 --", "acct-00000000000000000000000000000000"} {
		if r.Select(id) == nil || r.Archive(id) == nil || r.Rename(id, "other") == nil {
			t.Fatal("invalid profile mutated")
		}
	}
	if _, err := r.db.Exec("DELETE FROM profile_selection"); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(r.db, root, "demo"); err == nil {
		t.Fatal("silently selected new account")
	}
}

func TestDefaultPortfolioBinding(t *testing.T) {
	ledger := []byte(fmt.Sprintf(`{"Version":1,"Mode":"demo","Account":"%x"}`, sha256.Sum256([]byte("demo|"+exampleKey))))
	if hit, err := MatchesDefault(ledger, "demo", exampleKey); err != nil || !hit {
		t.Fatal(hit, err)
	}
	if hit, err := MatchesDefault(ledger, "demo", "other"); err != nil || hit {
		t.Fatal(hit, err)
	}
	if _, err := MatchesDefault(ledger, "live", exampleKey); err == nil {
		t.Fatal("wrong ledger mode accepted")
	}
	if _, err := MatchesDefault([]byte("{}"), "demo", exampleKey); err == nil {
		t.Fatal("bad ledger accepted")
	}
}

func TestConcurrentCreationAndSelection(t *testing.T) {
	testMaster(t, 5)
	r := testRegistry(t, t.TempDir(), "paper")
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := r.Create(fmt.Sprintf("账户%d", i), "demo", 0, fmt.Sprint("key", i), fmt.Sprint("secret", i))
			if err != nil {
				t.Error(err)
				return
			}
			if err := r.Select(p.ID); err != nil {
				t.Error(err)
			}
			if k, _, err := r.Credentials(p.ID); err != nil || k != fmt.Sprint("key", i) {
				t.Error("crossed credentials", err)
			}
		}()
	}
	wg.Wait()
	if all, err := r.List(); err != nil || len(all) != 13 {
		t.Fatal(len(all), err)
	}
}
