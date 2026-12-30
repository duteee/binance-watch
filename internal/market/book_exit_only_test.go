package market

import (
	"fmt"
	"testing"
	"time"

	"binance-trader/internal/model"
)

func TestBookExitOnlyPreservesPoolAndShards(t *testing.T) {
	e := NewEngine()
	var pool []model.SymbolMeta
	var symbols []string
	for i := 0; i <= derivativeMaxStreams; i++ {
		sym := fmt.Sprintf("F%03dUSDT", i)
		symbols = append(symbols, sym)
		pool = append(pool, model.SymbolMeta{Symbol: sym, TickSize: 1})
	}
	e.SetUniverse(pool)
	first := symbols[0]
	e.OnTick(model.Tick{Symbol: first, Price: 100, TS: time.Now()})
	e.OnBook(first, 99, 101)
	d := BookDemand{ExitOnly: func(sym string) bool { m, _ := e.Meta(sym); return m.ExitOnly }}
	before := d.groups("wss://example.test", "futures", symbols)
	const added = "AAAUSDT"
	tracked := map[string]float64{first: 2, added: 0.25}
	metas, changed := e.SyncExitOnly(tracked)
	if !changed || len(metas) != len(pool)+1 {
		t.Fatal("missing extra order symbol")
	}
	if m, ok := e.Meta(added); !ok || !m.ExitOnly || m.TickSize != 0.25 {
		t.Fatal("extra order must not be eligible", m)
	}
	after := d.groups("wss://example.test", "futures", append(symbols, added))
	if len(after) != len(before)+2 {
		t.Fatal("expected two separate exit-only shards", len(after))
	}
	for i, g := range before {
		if after[i].url != g.url {
			t.Fatal("existing subscription replaced", i)
		}
	}
	if _, changed := e.SyncExitOnly(tracked); changed {
		t.Fatal("unchanged holdings triggered a refresh")
	}
	if _, changed := e.SyncExitOnly(nil); !changed {
		t.Fatal("orphan retained")
	}
	if _, ok := e.Meta(added); ok {
		t.Fatal("closed exposure still tracked")
	}
	if m, ok := e.Meta(first); !ok || m.ExitOnly || m.TickSize != 1 || m.LastPrice != 100 || e.PointCount(first) != 1 {
		t.Fatal("active symbol changed", m)
	}
	if b, a := e.BidAsk(first); b != 99 || a != 101 {
		t.Fatal("existing quote lost", b, a)
	}
}
