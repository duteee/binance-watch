package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"binance-trader/internal/model"
)

func TestOptionalJournalAnnotationCannotInvalidateOrExposeLedger(t *testing.T) {
	db := openTestDB(t, t.TempDir())
	acct := db.Account("a")
	for i, fn := range []JournalAnnotator{
		func(string, any) []byte { panic("failed projection") },
		func(string, any) []byte { return []byte("broken") },
		func(string, any) []byte { return []byte(`[{"test":"private"}]`) },
		nil,
	} {
		db.SetJournalAnnotator(fn)
		if err := acct.AppendSignal(model.Signal{ID: int64(i), JournalMode: "paper"}); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := db.SQL().QueryRow("SELECT count(*) FROM signals WHERE json_type(body,'$._notice')='array'").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	got := acct.LoadRecentSignals(10)
	data, _ := json.Marshal(got)
	if len(got) != 4 || got[1].JournalMode != "" || strings.Contains(string(data), "private") {
		t.Fatal("notification metadata leaked")
	}
}

func TestLedgerHasPriorityWhenOnlyOriginalRecordFits(t *testing.T) {
	db := openTestDB(t, t.TempDir())
	acct := db.Account("a")
	state := map[string]any{"Version": 1, "Account": "a", "Cash": 100, "Mode": "paper"}
	if err := acct.SavePortfolio(state, nil, nil); err != nil {
		t.Fatal(err)
	}
	var pages int
	if err := db.SQL().QueryRow("PRAGMA page_count").Scan(&pages); err != nil {
		t.Fatal(err)
	}
	var limit int
	if err := db.SQL().QueryRow("PRAGMA max_page_count=" + fmt.Sprint(pages)).Scan(&limit); err != nil || limit != pages {
		t.Fatal(err, limit)
	}
	extra := []byte(`["` + strings.Repeat("x", 16384) + `"]`)
	db.SetJournalAnnotator(func(string, any) []byte { return extra })
	if err := acct.AppendSignal(model.Signal{ID: 23}); err != nil {
		t.Fatal(err)
	}
	checks := 0
	state["Cash"] = 110
	order := model.Order{ID: 1, ClientID: "ABC", Status: "FILLED", FilledQty: 2}
	err := acct.SavePortfolioIf(state, &order, func(tx *sql.Tx, id string) error {
		checks++
		return nil
	})
	if err != nil || checks != 2 {
		t.Fatalf("admission must be rechecked after rollback, checks=%d err=%v", checks, err)
	}
	for table, want := range map[string]int{"orders": 1, "fills": 1, "ledger_entries": 2, "signals": 1} {
		var count int
		if err := db.SQL().QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != want {
			t.Fatalf("%s count=%d err=%v", table, count, err)
		}
	}
	var cash float64
	if err := db.SQL().QueryRow("SELECT cash FROM snapshots").Scan(&cash); err != nil || cash != 110 {
		t.Fatal("trade not committed", cash, err)
	}
}
