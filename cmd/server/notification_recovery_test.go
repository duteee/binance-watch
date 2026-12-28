package main

import (
	"errors"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"binance-trader/internal/execution"
	"binance-trader/internal/model"
	"binance-trader/internal/notify"
	"binance-trader/internal/store"
)

// The child writes the business ledger and exits without Publish for the
// committed facts. The parent owns the only destination, a local TLS fixture.
func TestRecoverLedgerAfterExitBeforePublication(t *testing.T) {
	const child = "BT_TEST_EXIT_AFTER_LEDGER"
	if root := os.Getenv(child); root != "" {
		db, err := store.OpenSQLite(root)
		if err != nil {
			t.Fatal(err)
		}
		c, err := notify.Open(db.SQL(), &http.Transport{})
		if err != nil {
			t.Fatal(err)
		}
		runners := &accountRunners{notifications: c}
		db.SetJournalAnnotator(runners.journalAnnotation)
		// A trigger makes any premature outbox insertion fail. The original
		// business commits must still succeed.
		if _, err := db.SQL().Exec(`CREATE TRIGGER stop_notify BEFORE INSERT ON notification_outbox BEGIN SELECT RAISE(ABORT,'unavailable'); END`); err != nil {
			t.Fatal(err)
		}
		for _, account := range []string{"a", "b"} {
			st := db.Account(account)
			sig := model.Signal{TS: time.Now(), StrategyID: "entry", JournalMode: "paper", Symbol: "BTCUSDT", Side: "LONG", Reason: "private detail"}
			if err := st.AppendSignal(sig); err != nil {
				t.Fatal(err)
			}
			o := model.Order{ClientID: "same-client", Mode: "paper", Universe: "spot", Symbol: sig.Symbol, Side: "SELL", Status: "FILLED", FilledQty: 1, UpdateTS: time.Now(), Err: "private detail"}
			a := execution.OrderActivity(o, "CLOSE", sig)
			// No prior transition is guessed from the current order status.
			o = execution.JournalOrder(o, nil, []model.Activity{a})
			if err := st.SaveStateWithReport(model.RuntimeState{Cash: 90}, &o, nil); err != nil {
				t.Fatal(err)
			}
		}
		os.Exit(29)
	}
	root := t.TempDir()
	db, err := store.OpenSQLite(root)
	if err != nil {
		t.Fatal(err)
	}
	c := headlessNotifications(t, db.SQL(), "a", "b")
	c.Close()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRecoverLedgerAfterExitBeforePublication$")
	cmd.Env = append(os.Environ(), child+"="+root)
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 29 {
		t.Fatalf("child failed: %v %s", err, output)
	}
	db, err = store.OpenSQLite(root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var raw string
	if err := db.SQL().QueryRow(`SELECT json_extract(body,'$._notice') FROM orders WHERE account_id='a'`).Scan(&raw); err != nil || strings.Contains(raw, "private detail") {
		t.Fatal("unsafe projection", err)
	}
	if _, err := db.SQL().Exec("DROP TRIGGER stop_notify"); err != nil {
		t.Fatal(err)
	}
	c, err = notify.Open(db.SQL(), &http.Transport{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, id := range []string{"a", "b"} {
		deadline := time.Now().Add(6 * time.Second)
		for {
			v, err := c.View(id)
			if err != nil {
				t.Fatal(err)
			}
			if len(v.Recent) == 2 && v.Recent[0].State == "sent" && v.Recent[1].State == "sent" {
				if v.Reliability.Recovered != 2 || v.Recent[0].Message != id+" paper BTCUSDT order.filled SELL" || v.Recent[1].Message != id+" paper BTCUSDT strategy.entry LONG" {
					t.Fatal("unexpected replay", v.Recent, v.Reliability)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("no recovery", id, v.Recent, v.Reliability)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}
