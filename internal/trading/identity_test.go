package trading

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestIdentityGuardUsesSignedAccountAndKeepsPause(t *testing.T) {
	for _, mode := range []string{Live, Demo} {
		t.Run(mode, func(t *testing.T) {
			c := tradingConfig(t, mode)
			d := fakeDesk(t, &c, t.TempDir(), &atomic.Int64{})
			const uid int64 = 9007199254740993
			var checked int
			d.RequireIdentity(func(got int64) error {
				checked++
				if got != uid {
					t.Fatal("inexact identity")
				}
				return nil
			})
			if r := d.RiskSnapshot(); !r.Halted || r.CanResume || r.Locks["identity"] == "" {
				t.Fatal("no initial identity guard", r)
			}
			if _, err := d.Place(t.Context(), ticket(mode, "spot")); err == nil || len(d.s.Pending) != 0 {
				t.Fatal("opened before verifying identity")
			}
			if err := d.PauseEntries("manual"); err != nil {
				t.Fatal(err)
			}
			d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v3/account" || strings.HasPrefix(r.Host, "demo-") != (mode == Demo) {
					t.Fatal("unexpected identity request", r.Method, r.Host, r.URL.Path)
				}
				signedParams(t, r, mode)
				return reply(200, `{"uid":9007199254740993}`)
			})
			d.verifyIdentity(t.Context())
			if r := d.RiskSnapshot(); checked != 1 || !r.Halted || r.Locks["identity"] != "" || r.Locks["manual"] != "manual" {
				t.Fatal("verification affected an unrelated pause", r)
			}
			if err := d.Resume("reviewed"); err != nil || d.Halted() {
				t.Fatal("verified ledger did not resume", err)
			}
		})
	}
}

func TestIdentityFailureBlocksEntryAndDrains(t *testing.T) {
	c := tradingConfig(t, Live)
	d := fakeDesk(t, &c, t.TempDir(), &atomic.Int64{})
	for _, body := range []string{`{}`, `{"uid":0}`, `{"uid":-1}`, `{"uid":"123"}`, `{"uid":1.5}`} {
		d.x.private.Transport = transport(func(*http.Request) (*http.Response, error) { return reply(200, body) })
		if err := d.x.checkIdentity(t.Context(), func(int64) error {
			t.Fatal("bound a malformed UID")
			return nil
		}); err == nil {
			t.Fatal("malformed identity accepted", body)
		}
	}
	d.x.private.Transport = transport(func(*http.Request) (*http.Response, error) {
		return reply(200, `{"uid":123}`)
	})
	d.RequireIdentity(func(int64) error { return errors.New("already bound") })
	drain, done := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	go func() {
		defer close(done)
		d.RunUntil(ctx, drain)
	}()
	for d.RiskSnapshot().Locks["identity"] != "already bound" && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	if !d.Halted() || d.Resume("ignore") == nil {
		t.Fatal("identity conflict could be bypassed")
	}
	close(drain)
	select {
	case <-done:
		if ctx.Err() != nil {
			t.Fatal("verification never reached the ledger guard")
		}
	case <-ctx.Done():
		t.Fatal("draining waited for the verification retry")
	}
}
