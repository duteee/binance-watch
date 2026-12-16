package hedge

import (
	"context"
	"errors"
	"testing"

	"binance-trader/internal/venue"
)

func TestDrillsConserveInventory(t *testing.T) {
	for _, s := range []string{"normal", "thin-exit", "reject-exit", "partial-perp", "unknown-perp", "unknown-repay", "unknown-buy", "reject-buy"} {
		t.Run(s, func(t *testing.T) {
			r, err := Drill(s)
			if err != nil || !r.Verified {
				t.Fatal(err, r.State.Review, r.State.Pending, r.State.Positions)
			}
			p := r.State.Completed[0]
			if !almost(r.Final.FreeBase, p.Dust) || p.Repaid < p.Loan || p.Perp != 0 {
				t.Fatalf("unsettled %+v", p)
			}
			if s == "normal" && (r.Submits != 3 || p.Fees["USDT"] <= 0 || p.Repaid <= p.Loan || r.State.Equity >= 100000) {
				t.Fatal(p, r.Submits, r.State.Equity)
			}
			if s == "thin-exit" {
				var legs []venue.Leg
				for _, e := range r.State.Recent {
					if e.Type == "INTENT" {
						legs = append(legs, e.Request.Leg)
					}
				}
				if len(legs) != 7 || legs[0] != venue.PerpSell || legs[1] != venue.MarginBuy || legs[2] != venue.PerpSell || legs[3] != venue.MarginBuy || legs[4] != venue.PerpSell || legs[5] != venue.MarginBuy || legs[6] != venue.Repay {
					t.Fatal(legs)
				}
			}
			if s == "partial-perp" && p.PerpEntry != 100 {
				t.Fatal(p)
			}
			seen := map[string]bool{}
			for _, e := range r.State.Recent {
				if e.Type == "INTENT" {
					if e.Request.Leg != venue.PerpSell && e.Request.Leg != venue.MarginBuy && e.Request.Leg != venue.Repay {
						t.Fatal("entry request in drill", e.Request)
					}
					if seen[e.Request.ID] {
						t.Fatal("resubmission")
					}
					seen[e.Request.ID] = true
				}
			}
			if (s == "unknown-perp" || s == "unknown-repay" || s == "unknown-buy") && len(seen) != 3 {
				t.Fatal(seen)
			}
		})
	}
}

type diskError struct{}

func (diskError) Save(State) error { return errors.New("disk full") }
func TestUnverifiedExitNeverSubmits(t *testing.T) {
	for _, reason := range []string{"storage", "stale", "zero bid", "no cash"} {
		b, v, c := setupDrill()
		switch reason {
		case "storage":
			b.log = diskError{}
		case "stale":
			v.Assets[c.Symbol].LastMS = 0
		case "zero bid":
			v.Assets[c.Symbol].Spot = 0
		case "no cash":
			v.Cash = 0
		}
		if err := b.exit(context.Background(), c.Symbol, "test"); err == nil || len(v.IDs) != 0 {
			t.Fatal(reason, err)
		}
	}
}

func TestNeverStripHedgeWhenBuyBookDisappears(t *testing.T) {
	b, v, c := setupDrill()
	ctx := context.Background()
	qty := b.Positions[c.Symbol].Perp
	v.cfg.Policy.Depth = 1
	if b.exit(ctx, c.Symbol, "book empty") == nil || len(v.IDs) != 0 || b.Positions[c.Symbol].Perp != qty || !b.Paused {
		t.Fatal("hedge lost")
	}
	v.cfg.Policy.Depth = 5000
	if err := b.exit(ctx, c.Symbol, "depth restored"); err != nil || len(b.Positions) > 0 {
		t.Fatal(err)
	}
}
