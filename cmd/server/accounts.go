package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"binance-trader/internal/account"
	"binance-trader/internal/api"
	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/hedge"
	"binance-trader/internal/market"
	"binance-trader/internal/venue"
)

// A replacement must finish its old websocket, REST catch-up and ledger
// writes before constructing a new monitor against the same journal.
type watcher struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (w *watcher) stop() {
	if w.cancel != nil {
		w.cancel()
		<-w.done
		w.cancel = nil
	}
}
func (w *watcher) start(ctx context.Context, m *account.Monitor) {
	sub, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	w.cancel = cancel
	w.done = done
	go func() { defer close(done); m.Run(sub) }()
}

func (w *watcher) replace(ctx context.Context, mgr *execution.Manager, c config.Config, b execution.Broker) {
	w.stop()
	if b.Mode() != "live" {
		mgr.SetAccount(nil, "", "")
		return
	}
	key := os.Getenv(c.Binance.APIKeyEnv)
	if c.Market.Universe != "futures" {
		mgr.SetAccount(nil, key, "")
		return
	}
	mon, err := account.New(account.Config{
		Network: c.Network(), APIBase: c.Binance.APIBase, WSBase: c.Binance.WSBase,
		APIKey: key, Secret: os.Getenv(c.Binance.APISecretEnv), Dir: "data/account",
		Owns: mgr.OwnsOrder, Symbols: mgr.TrackedSymbols,
	})
	if err != nil {
		slog.Error("账户监控不可用，停止新增风险", "error", err)
		mgr.SetAccount(nil, key, "无法建立账户监控，禁止新增风险")
		return
	}
	mgr.SetAccount(mon, key, "")
	w.start(ctx, mon)
}

func startPairs(ctx context.Context, file string, live bool, c config.Config, m *execution.Manager, s *api.Server, meter *market.TrafficMeter) (func(), error) {
	if file == "" {
		if live {
			return nil, errors.New("未指定独立配对配置")
		}
		return func() {}, nil
	}
	if !live {
		return nil, errors.New("配对模拟任务已移除")
	}
	if c.Binance.LiveTrading {
		return nil, errors.New("单市场实盘与存量退出不得共用交易进程")
	}
	cfg, err := hedge.Load(file)
	if err != nil {
		return nil, err
	}
	r := m.RiskSnapshot()
	if len(r.Positions) != 0 || len(r.Pending) != 0 || r.Locks["storage"] != "" {
		return nil, errors.New("先核对旧交易通道的风险与账本")
	}
	var service *hedge.Service
	if !c.AccountPermissions("legacy").Controlled {
		return nil, errors.New("配对实盘缺少独立控制令牌")
	}
	id := os.Getenv("BT_PAIR_API_KEY")
	secret := os.Getenv("BT_PAIR_API_SECRET")
	policy := c.Network()
	v, err := venue.NewBinance(id, secret, policy)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join("data", "pairs", "live")
	mon, err := account.New(account.Config{Network: policy, APIKey: id, Secret: secret, Dir: filepath.Join(dir, "account"),
		Limits:  account.Limits{MinLiquidationPct: cfg.MinLiquidationPct},
		Symbols: func() []string { return append([]string(nil), cfg.Symbols...) },
		Owns: func(sym, client string, order int64) bool {
			if service == nil {
				return false
			}
			var view hedge.View
			if json.Unmarshal(service.Snapshot(), &view) != nil {
				return false
			}
			for _, e := range view.Recent {
				if e.Symbol != sym || e.Request == nil || e.Request.Leg != venue.PerpBuy && e.Request.Leg != venue.PerpSell {
					continue
				}
				if client != "" && e.Request.ID == client || order > 0 && e.Result != nil && e.Result.ID == fmt.Sprint(order) {
					return true
				}
			}
			return false
		},
	})
	if err != nil {
		return nil, err
	}
	service, err = hedge.NewService(cfg, dir, id, v, policy)
	if err != nil {
		return nil, err
	}
	s.SetPairs(service, mon)
	sub, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	if mon != nil {
		wg.Add(1)
		go func() { defer wg.Done(); mon.Run(sub) }()
	}
	wg.Add(1)
	go func() { defer wg.Done(); service.Run(sub, meter) }()
	slog.Warn("已载入旧账本，仅可退出已有配对仓位", "mode", service.Mode(), "symbols", cfg.Symbols)
	return func() { cancel(); wg.Wait() }, nil
}
