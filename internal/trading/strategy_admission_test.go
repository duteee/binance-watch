package trading

import (
	"errors"
	"net/http"
	"testing"

	"binance-trader/internal/strategyx"
)

// No network is used. The signed spot account lookup is the last blocking
// request before a live order is reserved. Change the library while it waits.
func TestStrategyAdmissionAfterAccountLookup(t *testing.T) {
	for _, action := range []string{"disable", "restart", "replace", "delete"} {
		t.Run(action, func(t *testing.T) {
			d, lib, def, sig, db := strategyOrderFixture(t, Live)
			started := make(chan struct{})
			release := make(chan struct{})
			d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v3/account" {
					t.Errorf("unexpected signed request %s %s", r.Method, r.URL.Path)
					return reply(400, "{}")
				}
				close(started)
				select {
				case <-release:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
				return reply(200, `{"canTrade":true,"balances":[{"asset":"USDT","free":"1000"}]}`)
			})
			result := make(chan error, 1)
			go func() {
				_, err := d.OpenFromSignalWithSize(t.Context(), sig, 100)
				result <- err
			}()
			select {
			case <-started:
			case err := <-result:
				t.Fatal("order never reached account lookup", err)
			}
			var err error
			switch action {
			case "disable", "restart":
				def.Enabled = false
				err = lib.UpdateVersion(def)
				if err == nil && action == "restart" {
					def.Enabled = true
					err = lib.UpdateVersion(def)
				}
			case "replace":
				def.Name += " new"
				err = lib.UpdateVersion(def)
			case "delete":
				err = lib.DeleteVersion(def.ID, def.Version)
			}
			close(release)
			if err != nil {
				t.Fatal(err)
			}
			if err := <-result; !errors.Is(err, strategyx.ErrInactiveStrategy) {
				t.Fatalf("stale entry passed admission or failed for the wrong reason: %v", err)
			}
			if d.Halted() || len(d.s.Pending)+len(d.busy)+len(d.s.Open) != 0 {
				t.Fatal("refused entry left risk or storage locks", d.RiskSnapshot())
			}
			var count int
			if err = db.SQL().QueryRow("SELECT count(*) FROM client_orders WHERE account_id=?", "default-live").Scan(&count); err != nil || count != 0 {
				t.Fatal("unapproved order id persisted", err, count)
			}
		})
	}
}
