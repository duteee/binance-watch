package modelsignal

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func testStore(t *testing.T) (*Store, Scope) {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	s, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	s.now = func() time.Time { return now }
	return s, Scope{AccountID: "first", StrategyID: "strat", Version: 2, Model: "momentum", Universe: "spot", Symbol: "BTCUSDT"}
}

func TestModelGrantIsolationAndExpiry(t *testing.T) {
	s, scope := testStore(t)
	g, token, err := s.Issue(scope)
	if err != nil || g.Scope != scope || token == "" {
		t.Fatal(g, err)
	}
	if _, _, err = s.Issue(scope); err != ErrConflict {
		t.Fatal(err)
	}
	if _, err = s.Authorize(g.ID); err != ErrDenied {
		t.Fatal("id granted access", err)
	}
	if rows, err := s.List("second"); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	if rows, err := s.List("first"); err != nil || len(rows) != 1 || rows[0].Values != nil {
		t.Fatal(rows, err)
	}
	if err = s.Revoke("second", g.ID); err != ErrDenied {
		t.Fatal(err)
	}
	for i := range 5 {
		_, err = s.Authorize(token)
		if i < 4 && err != nil || i == 4 && err != ErrSlow {
			t.Fatal(i, err)
		}
	}
	if err = s.Revoke(scope.AccountID, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Authorize(token); err != ErrDenied {
		t.Fatal(err)
	}
	if _, err = s.Submit(token, 1, g.CreatedAt, map[string]float64{"ok": 1}); err != ErrDenied {
		t.Fatal(err)
	}
	g, token, err = s.Issue(scope)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Unix(g.ExpiresAt, 0) }
	if _, err = s.Authorize(token); err != ErrDenied {
		t.Fatal(err)
	}
	if rows, err := s.List("first"); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}

func TestModelFeatureWireFormat(t *testing.T) {
	for _, raw := range []string{
		`[]`, `null`, `{}`, `{"score":null}`, `{"score":"1"}`, `{"score":true}`,
		`{"score":1e400}`, `{"score":0,"\u0073core":1}`, `{"bad.key":1}`,
		`{"score":1}{}`, `{"score":1`, `{"score":1,}`,
	} {
		if _, err := DecodeValues([]byte(raw)); err != ErrValues {
			t.Fatal(raw, err)
		}
	}
	got, err := DecodeValues([]byte(`{"score":0,"Score":1,"signed":-0.25}`))
	if err != nil || len(got) != 3 || got["score"] != 0 || got["Score"] != 1 || got["signed"] != -0.25 {
		t.Fatal(got, err)
	}
}

func TestModelReportValidationAndDurability(t *testing.T) {
	s, scope := testStore(t)
	g, token, err := s.Issue(scope)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(g.CreatedAt+60, 123000000)
	s.now = func() time.Time { return now }
	var received Signal
	s.OnSignal(func(sig Signal) error { received = sig; return nil })
	tooMany := map[string]float64{}
	for i := range 33 {
		tooMany[fmt.Sprintf("v%d", i)] = 1
	}
	for _, bad := range []map[string]float64{nil, {"x.y": 1}, {"x": math.NaN()}, {"x": math.Inf(-1)}, tooMany} {
		if _, err := s.Submit(token, 4, now.Unix(), bad); err != ErrValues {
			t.Fatal(bad, err)
		}
	}
	values := map[string]float64{"score": 0.8}
	for _, at := range []int64{now.Unix() - 31, now.Unix() + 1} {
		if _, err := s.Submit(token, 4, at, values); err != ErrReplay {
			t.Fatal(at, err)
		}
	}
	id, err := s.Submit(token, 4, now.Unix()-1, values)
	if err != nil || id == "" || received.ID != id || received.AccountID != "first" || received.StrategyID != scope.StrategyID || received.Model != scope.Model ||
		received.Symbol != scope.Symbol || received.Version != scope.Version || received.SwitchRevision != 4 || received.TimeMS != now.UnixMilli() {
		t.Fatal(received, err)
	}
	s, err = New(s.db)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return now }
	if _, err = s.Authorize(token); err != nil {
		t.Fatal(err)
	}
	var calls int
	s.OnSignal(func(Signal) error { calls++; return errors.New("refused") })
	for _, at := range []int64{now.Unix() - 2, now.Unix() - 1} {
		if _, err = s.Submit(token, 4, at, values); err != ErrReplay {
			t.Fatal(at, err)
		}
	}
	if _, err = s.Submit(token, 4, now.Unix(), values); err != ErrDispatch {
		t.Fatal(err)
	}
	if _, err = s.Submit(token, 4, now.Unix(), values); err != ErrReplay || calls != 1 {
		t.Fatal(calls, err)
	}
	rows, err := s.List(scope.AccountID)
	if err != nil || len(rows) != 1 || rows[0].LastAt != now.Unix() || rows[0].Values["score"] != 0.8 {
		t.Fatal(rows, err)
	}
	var delivered, rejected int
	if err = s.db.QueryRow("SELECT sum(state='delivered'),sum(state='rejected') FROM model_reports").Scan(&delivered, &rejected); err != nil || delivered != 1 || rejected != 1 {
		t.Fatal(delivered, rejected, err)
	}
}

func TestModelReportConcurrentAndBounded(t *testing.T) {
	s, scope := testStore(t)
	g, token, err := s.Issue(scope)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	s.OnSignal(func(Signal) error { calls.Add(1); return nil })
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			_, err := s.Submit(token, 0, g.CreatedAt, map[string]float64{"score": 0})
			if err != nil && err != ErrReplay && err != ErrSlow {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
	for i := range 130 {
		now := time.Unix(g.CreatedAt+int64(i)+1, 0)
		s.now = func() time.Time { return now }
		if _, err := s.Submit(token, 0, now.Unix(), map[string]float64{"score": 1}); err != nil {
			t.Fatal(i, err)
		}
	}
	var count int
	if err := s.db.QueryRow("SELECT count(*) FROM model_reports").Scan(&count); err != nil || count != 128 {
		t.Fatal(count, err)
	}
}

func TestModelUncertainReceiptAndRevocationSurviveRestart(t *testing.T) {
	s, scope := testStore(t)
	g, token, err := s.Issue(scope)
	if err != nil {
		t.Fatal(err)
	}
	s.OnSignal(func(sig Signal) error {
		if sig.ExitEntryID != "frozen" {
			t.Fatal(sig.ExitEntryID)
		}
		return fmt.Errorf("dispatch: %w", ErrUncertain)
	})
	values := map[string]float64{"score": 1}
	if _, err = s.SubmitScoped(token, 1, g.CreatedAt, values, "frozen"); err != ErrUncertain {
		t.Fatal(err)
	}
	var state string
	if err = s.db.QueryRow("SELECT state FROM model_reports WHERE grant_id=?", g.ID).Scan(&state); err != nil || state != "unknown" {
		t.Fatal(state, err)
	}
	if _, err = s.Submit(token, 1, g.CreatedAt, values); err != ErrReplay {
		t.Fatal(err)
	}
	if err = s.Revoke(scope.AccountID, g.ID); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(s.db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = restarted.Authorize(token); err != ErrDenied {
		t.Fatal("revoked bearer revived", err)
	}
}
