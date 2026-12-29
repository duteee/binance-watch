package api

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

func rankEventRequest() backtestRequest {
	d := historyStrategy("standing == 1")
	d.Rankings = map[string]strategyx.Ranking{"standing": {Expr: "close"}}
	d.EntryRules[0].Trigger = &strategyx.Trigger{Type: strategyx.TriggerTrade, Edge: "level"}
	return backtestRequest{
		Strategy: d, Symbol: "ETHUSDT", StartTime: historyMonday, EndTime: historyMonday + 300, IncludeCandles: true,
		EventReplay: &strategyx.EventReplay{Mode: "events", Events: []strategyx.MarketEvent{
			{Type: "trade", Symbol: "ETHUSDT", TimeMS: historyMonday*1000 + 1100, Price: 99},
			{Type: "trade", Symbol: "ETHUSDT", TimeMS: historyMonday*1000 + 1200, Price: 100},
		}},
	}
}

func TestSingleEventRankingUsesOriginalPeersAndLastConfirmedBar(t *testing.T) {
	const eth, sol = "ETHUSDT", "SOLUSDT"
	group := []string{eth, sol}
	for _, tc := range []struct {
		name                                       string
		peer                                       float64
		empty, fixedScope, explicit, exitOnly, win bool
	}{
		{name: "peer leads", peer: 110},
		{name: "first event uses prior closes", peer: 90, win: true},
		{name: "empty pool cannot imply rank one", empty: true},
		{name: "fixed scope retains peer", fixedScope: true, empty: true, peer: 110},
		{name: "explicit group excludes exit-only peer", explicit: true, exitOnly: true, peer: 110, win: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := newTestServer(t)
			if !tc.empty {
				s.engine.(*market.Engine).SetUniverse([]model.SymbolMeta{{Symbol: eth}, {Symbol: sol, ExitOnly: tc.exitOnly}})
			}
			f := &historyFeed{series: map[strategyx.SeriesKey][]model.Candle{
				{Symbol: eth, Timeframe: "5m"}: historyCandles(historyMonday-300, 300, 100, 99, 100),
				{Symbol: sol, Timeframe: "5m"}: historyCandles(historyMonday-300, 300, tc.peer, 100, tc.peer),
			}}
			s.SetKlinesFetcher(f)
			req := rankEventRequest()
			if tc.fixedScope {
				req.Strategy.Scope = strategyx.Scope{Type: "symbol", Symbols: group}
			}
			if tc.explicit {
				req.Strategy.Rankings["standing"] = strategyx.Ranking{Expr: "close", Symbols: group}
			}
			r := historyResult(t, s, req)
			if len(r.Candles) != 2 || r.Candles[0].TS != historyMonday || (len(r.Trades) == 1) != tc.win {
				t.Fatalf("warmup, rank or trade mismatch %+v", r)
			}
			if tc.win && (r.Trades[0].EntrySignalTimeMS != req.EventReplay.Events[0].TimeMS || r.Trades[0].EntryTimeMS != req.EventReplay.Events[1].TimeMS) {
				t.Fatal(r.Trades)
			}
			rows := r.MarketSnapshot.Rankings[0].Rows
			if (len(rows) > 0 && rows[0].Symbol == eth) != tc.win {
				t.Fatal("end snapshot disagrees with the same scores at the first trade", rows)
			}
		})
	}
}

func TestEventMembershipChangesWithinRankBarAndRoundTrips(t *testing.T) {
	s, _, _ := newTestServer(t)
	f := &historyFeed{series: map[strategyx.SeriesKey][]model.Candle{
		{Symbol: "ETHUSDT", Timeframe: "5m"}: historyCandles(historyMonday-300, 300, 100, 101, 102),
		{Symbol: "SOLUSDT", Timeframe: "5m"}: historyCandles(historyMonday-300, 300, 120, 121, 122),
	}}
	s.SetKlinesFetcher(f)
	req := rankEventRequest()
	req.Membership = &membershipRequest{Mode: "inline", Snapshots: []strategyx.PoolSnapshot{
		{At: historyMonday - 60, Symbols: []string{"OLDUSDT"}},
		{At: historyMonday, Until: historyMonday + 2, Symbols: []string{"ETHUSDT", "SOLUSDT"}},
		{At: historyMonday + 3, Until: historyMonday + 6, Symbols: []string{"ETHUSDT"}},
		{At: historyMonday + 601, Symbols: []string{"FUTUREUSDT"}},
	}}
	for _, sec := range []int64{2, 3, 4} {
		req.EventReplay.Events = append(req.EventReplay.Events, strategyx.MarketEvent{Type: "trade", Symbol: req.Symbol, TimeMS: (historyMonday + sec) * 1000, Price: 100})
	}
	r := historyResult(t, s, req)
	if len(f.calls) != 2 || len(r.Trades) != 1 || r.Trades[0].EntrySignalTimeMS != (historyMonday+3)*1000 || r.Trades[0].EntryTimeMS != (historyMonday+4)*1000 {
		t.Fatalf("unexpected peer, unknown eligibility or obsolete ranking: %v %+v", f.calls, r)
	}
	if r.UnknownBars != 2 || len(r.Membership) != 4 || !r.Membership[1].Unknown || !r.Membership[3].Unknown || r.Membership[3].Until != historyMonday+601 {
		t.Fatalf("lost intrabar change %+v", r.Membership)
	}
	req.Membership.Snapshots = r.Membership
	if second := historyResult(t, s, req); !reflect.DeepEqual(second, r) {
		t.Fatalf("exported timeline changed the report %+v", second)
	}
	req.Portfolio = &strategyx.PortfolioOptions{Symbols: []string{"ETHUSDT"}, Allocation: "strategy"}
	req.IncludeCandles = false
	p := replayResult(t, s, req)
	if !reflect.DeepEqual(p.Membership, r.Membership) || len(p.Trades) != 1 || p.Trades[0].EntrySignalTimeMS != r.Trades[0].EntrySignalTimeMS {
		t.Fatal(p)
	}
}

func TestEventMembershipShorterClosesAndUnknownGaps(t *testing.T) {
	s, _, _ := newTestServer(t)
	s.SetKlinesFetcher(&historyFeed{series: map[strategyx.SeriesKey][]model.Candle{
		{Symbol: "ETHUSDT", Timeframe: "5m"}: historyCandles(historyMonday, 300, 100, 101),
		{Symbol: "ETHUSDT", Timeframe: "1m"}: historyCandles(historyMonday, 60, 100, 100, 100, 100, 100, 100, 100, 100, 100, 100),
	}})
	d := historyStrategy("price > 0")
	d.EntryRules[0].Trigger = &strategyx.Trigger{Type: "barClose", Timeframe: "1m"}
	rows := []strategyx.PoolSnapshot{{At: historyMonday + 60, Until: historyMonday + 61, Symbols: []string{"ETHUSDT"}}}
	req := backtestRequest{Strategy: d, Symbol: "ETHUSDT", StartTime: historyMonday, EndTime: historyMonday + 300,
		Membership: &membershipRequest{Mode: "inline", Snapshots: rows}}
	// The 1m signal is valid. Expiry before the next 5m open must cancel the order.
	if r := historyResult(t, s, req); len(r.Trades) != 0 || r.UnknownBars != 2 || !slices.Equal(r.Membership[1].Symbols, rows[0].Symbols) {
		t.Fatal(r)
	}
	rows[0].Until = 0
	rows[0].At = historyMonday + 601
	historyHTTP(t, s, t.Context(), req, http.StatusBadRequest)
	req.Portfolio = &strategyx.PortfolioOptions{Symbols: []string{req.Symbol}}
	historyHTTP(t, s, t.Context(), req, http.StatusBadRequest)
	rows[0].At = historyMonday + 180
	r := replayResult(t, s, req)
	if r.UnknownBars != 0 || !strings.Contains(strings.Join(r.Warnings, " "), "历史监控池成分缺口") || len(r.Trades) != 1 || r.Trades[0].EntrySignalTimeMS != (historyMonday+180)*1000 {
		t.Fatal(r)
	}
}

func TestEventMembershipExportRespectsSnapshotLimit(t *testing.T) {
	rows := make([]strategyx.PoolSnapshot, backtestMaxBars)
	for i := range rows {
		at := int64(2 * i)
		rows[i] = strategyx.PoolSnapshot{At: at, Until: at + 1, Symbols: []string{"A"}}
	}
	window := replayWindow{events: true, first: 0, last: 2*backtestMaxBars - 60, period: 60}
	h := &backtestHistory{market: &strategyx.MarketData{}}
	if err := h.attachHistory(rows, window); err != nil {
		t.Fatal(err)
	}
	raw := h.market.History.Snapshots()
	exported := h.exportMembership(slices.Clone(raw))
	if len(exported) != backtestMaxBars || len(h.warnings) > 0 {
		t.Fatal(len(exported), h.warnings)
	}
	if err := h.attachHistory(exported, window); err != nil || !reflect.DeepEqual(raw, h.market.History.Snapshots()) {
		t.Fatal("large export lost validity gaps", err)
	}
}

func TestRebuildEventHistoryRejectsExtraBoundaryBeforeLoading(t *testing.T) {
	s, _, _ := newTestServer(t)
	f := &historyFeed{}
	s.SetKlinesFetcher(f)
	req := rankEventRequest()
	req.EndTime = req.StartTime + 300*(backtestMaxBars-1)
	req.Membership = &membershipRequest{Mode: "rebuild", Candidates: []string{"ETHUSDT"}}
	r := historyHTTP(t, s, t.Context(), req, http.StatusBadRequest)
	if len(f.calls) > 0 || !strings.Contains(r.Body.String(), "14999") {
		t.Fatalf("unnecessary requests %v: %s", f.calls, r.Body)
	}
}
