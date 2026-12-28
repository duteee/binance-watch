package monitoring

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"binance-trader/internal/model"
)

func TestConcurrentAccountAlerts(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	a := model.Status{AccountID: "front", LastTickAgeMs: 5500}
	b := model.Status{AccountID: "other", LastTickAgeMs: 5500, DailyLossLimit: 100, DailyPnL: -90}
	a.Health, b.Health = Evaluate(a), Evaluate(b)
	var history alertHistory
	history.observe([]model.Status{a, b})
	history.observe([]model.Status{b, a})
	if strings.Count(logs.String(), "level=WARN") != 2 || !strings.Contains(logs.String(), "account=other") {
		t.Fatal("missing background or repeated shared feed alert", logs.String())
	}
	b.DailyPnL = 0
	b.Health = Evaluate(b)
	history.observe([]model.Status{a, b})
	if strings.Count(logs.String(), "level=INFO") != 1 || strings.Count(logs.String(), "account=other") != 2 {
		t.Fatal("wrong account recovery", logs.String())
	}
}

func TestThresholdsAndHeadlessWarnings(t *testing.T) {
	s := model.Status{Universe: "spot", LastTickAgeMs: 2001, WeightPerMin: 750, WeightLimit: 1000,
		OpenPositions: 7, MaxOpenPositions: 10, DailyPnL: -80, DailyLossLimit: 100, BudgetWarning: "预算超出"}
	s.Health = Evaluate(s)
	if s.Health.Tick != warn || s.Health.Weight != warn || s.Health.DailyLoss != critical || s.Health.Positions != warn {
		t.Fatal(s.Health)
	}
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	Run(ctx, func() (model.Status, bool) { cancel(); return s, true })
	reportChanges(s, s)
	if strings.Count(logs.String(), "level=WARN") != 5 || !strings.Contains(logs.String(), "预算超出") {
		t.Fatal(logs.String())
	}
	reportChanges(s, model.Status{})
	if strings.Count(logs.String(), "level=INFO") != 5 {
		t.Fatal(logs.String())
	}
	s.LastTickAgeMs = 5001
	s.WeightPerMin = 950
	s.OpenPositions = 10
	h := Evaluate(s)
	if h.Tick != critical || h.Weight != critical || h.Positions != critical {
		t.Fatal(h)
	}
	s.FeedMode = "offline"
	s.MaxOpenPositions, s.WeightLimit, s.DailyLossLimit = 0, 0, 0
	if Evaluate(s) != (model.HealthLevels{}) {
		t.Fatal("disabled checks still reported")
	}
}
