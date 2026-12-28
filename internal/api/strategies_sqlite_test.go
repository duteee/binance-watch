package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
)

func TestSQLiteStrategyHTTPVersionAndAccountIsolation(t *testing.T) {
	srv, _, _ := newTestServer(t)
	dir := t.TempDir()
	db, err := store.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	encode := func(v any) []byte {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	original := strategyx.DefaultStrategy(config.Default())
	original.Enabled, original.Version = true, 0
	if err := os.WriteFile(filepath.Join(dir, "legacy.json"), encode(original), 0600); err != nil {
		t.Fatal(err)
	}
	live, err := strategyx.NewSQLiteStore(db.SQL(), dir, "default-live")
	if err != nil {
		t.Fatal(err)
	}
	paper, err := strategyx.NewSQLiteStore(db.SQL(), dir, "default-paper")
	if err != nil {
		t.Fatal(err)
	}
	srv.SetStrategyStore(paper)
	check := func(method, suffix string, body []byte, want int) string {
		t.Helper()
		path := "/api/strategies/" + original.ID + suffix
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Echo().ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s returned %d want %d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		return rec.Body.String()
	}
	// A full-definition switch sent twice must not create a new version.
	check(http.MethodPut, "", encode(original), 200)
	check(http.MethodPut, "", encode(original), 200)
	for _, st := range []*strategyx.SQLiteStore{paper, live} {
		if v, err := st.Get(original.ID); err != nil || !v.Enabled || v.Version != 0 {
			t.Fatal("account switch changed shared definition", v, err)
		}
	}
	var body map[string]any
	if err := json.Unmarshal(encode(original), &body); err != nil {
		t.Fatal(err)
	}
	delete(body, "version")
	check(http.MethodPut, "", encode(body), 400)
	body["version"] = 0
	delete(body, "enabled")
	check(http.MethodPut, "", encode(body), 400)
	for _, suffix := range []string{"", "?version=", "?version=-1", "?version=0&version=1", "?version=no"} {
		check(http.MethodDelete, suffix, nil, 400)
	}
	change := *original
	change.Name += " changed"
	change.Enabled = false
	for _, msg := range []string{
		check(http.MethodPut, "", encode(change), 409),
		check(http.MethodDelete, "?version=0", nil, 409),
	} {
		if !strings.Contains(msg, "克隆") || !strings.Contains(msg, "停用") {
			t.Fatalf("missing actionable conflict: %s", msg)
		}
	}
	if def, err := paper.Get(change.ID); err != nil || !def.Enabled || def.Name != original.Name {
		t.Fatal("failed edit changed paper activation", def, err)
	}
	check(http.MethodPost, "/clone", []byte(`{"id":"clone"}`), 201)
	for _, st := range []*strategyx.SQLiteStore{paper, live} {
		if def, err := st.Get("clone"); err != nil || def.Enabled {
			t.Fatal("clone inherited an activation", def, err)
		}
	}
	srv.SetStrategyStore(live)
	disable := *original
	disable.Enabled = false
	check(http.MethodPut, "", encode(disable), 200)
	srv.SetStrategyStore(paper)
	check(http.MethodPut, "", encode(change), 200)
	check(http.MethodPut, "", encode(original), 409)
	check(http.MethodDelete, "?version=0", nil, 409)
	if def, err := live.Get(original.ID); err != nil || def.Enabled || def.Version != 1 {
		t.Fatal("stale version enabled live", def, err)
	}
	check(http.MethodDelete, "?version=1", nil, 200)
	check(http.MethodDelete, "?version=1", nil, 404)
	check(http.MethodPut, "", encode(original), 409)
}

func TestFileStrategyHTTPDeleteKeepsOldContract(t *testing.T) {
	srv, _, _ := newTestServer(t)
	for _, want := range []int{http.StatusOK, http.StatusBadRequest} {
		req := httptest.NewRequest(http.MethodDelete, "/api/strategies/"+strategyx.DefaultStrategyID, nil)
		rec := httptest.NewRecorder()
		srv.Echo().ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("legacy DELETE returned %d: %s", rec.Code, rec.Body.String())
		}
	}
}
