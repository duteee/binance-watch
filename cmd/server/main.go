package main

import (
	"context"
	"encoding/json"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"binance-trader/internal/api"
	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/notify"
	"binance-trader/internal/store"
	"binance-trader/internal/strategy"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})))
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfgPath := flag.String("config", envOr("BT_CONFIG", "configs/config.json"), "config file path")
	flag.Parse()

	cfgMgr, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	cfg := cfgMgr.Get()
	if cfg.Market.Feed == "" {
		cfg.Market.Feed = "binance"
	}

	st, err := store.NewFileStore("data")
	if err != nil {
		return err
	}
	defer st.Close()

	eng := market.NewEngine()
	hub := api.NewHub()
	nt := notify.New(cfg.Notify.WebhookURL)

	// 执行通道恒为实盘：仅当 liveTrading=true 且密钥齐备时接真实通道，
	// 否则使用拒单通道（信号照常记录与展示，绝不下单、绝不模拟撮合）。
	bb := execution.NewBinanceBroker(cfg)
	var broker execution.Broker
	if bb.Enabled() {
		broker = bb
		slog.Warn("LIVE TRADING ENABLED: real orders will be placed on Binance")
	} else {
		broker = &execution.DisabledBroker{}
		slog.Error("实盘未启用（liveTrading 或密钥缺失）：信号只记录不下单")
	}

	mgr := execution.NewManager(cfgMgr.Get, eng, broker, st, nt, func(kind string, v any) {
		switch kind {
		case "order":
			hub.BroadcastEvent("order", v)
		case "position":
			hub.BroadcastEvent("positions", v)
		case "status":
			hub.BroadcastEvent("statusPing", nil)
		}
	})

	srv := api.NewServer(cfgMgr, eng, mgr, st, hub, broker)
	cfgMgr.SetRuntime("binance")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		slog.Info("shutdown signal received")
		cancel()
	}()

	var feedMu sync.Mutex
	var bf *market.BinanceFeed
	var bfCancel context.CancelFunc

	startBinance := func(feed *market.BinanceFeed, metas []model.SymbolMeta) {
		feedMu.Lock()
		if bf != nil {
			feedMu.Unlock()
			slog.Warn("duplicate binance feed start ignored")
			return
		}
		bf = feed
		eng.SetUniverse(metas)
		feedMu.Unlock()
		srv.SetFeed("binance", "connecting")
		api.SetWeightFuncs(feed.Weight().Used, feed.Weight().Limit)
		slog.Info("binance feed starting", "symbols", len(metas), "universe", cfgMgr.Get().Market.Universe, "apiBase", cfgMgr.Get().Binance.APIBase, "wsBase", cfgMgr.Get().Binance.WSBase)
		// 先回填 65 分钟真实 K 线历史，再接实时流：5m/15m 与量比开箱即有真实数据。
		syms := make([]string, len(metas))
		for i, m := range metas {
			syms[i] = m.Symbol
		}
		seedCtx, seedCancel := context.WithTimeout(ctx, 40*time.Second)
		feed.SeedHistory(seedCtx, eng, syms)
		seedCancel()
		bctx, bc := context.WithCancel(ctx)
		feedMu.Lock()
		bfCancel = bc
		feedMu.Unlock()
		go feed.RunWS(bctx, eng.OnTick, eng.OnBook, func() []string {
			ms := eng.Metas()
			out := make([]string, len(ms))
			for i, m := range ms {
				out[i] = m.Symbol
			}
			return out
		}, func(s string) { srv.SetFeed("binance", s) })
	}

	// 真实行情启动：发现失败则每 5 秒重试（状态显示 reconnecting），不回退任何模拟源。
	var startWithRetry func()
	startWithRetry = func() {
		go func() {
			for ctx.Err() == nil {
				feedMu.Lock()
				alive := bf != nil
				feedMu.Unlock()
				if alive {
					return
				}
				probe := market.NewBinanceFeed(cfgMgr.Get())
				dctx, cancel2 := context.WithTimeout(ctx, 15*time.Second)
				metas, derr := probe.Discover(dctx)
				cancel2()
				if derr == nil && len(metas) > 0 {
					startBinance(probe, metas)
					return
				}
				srv.SetFeed("binance", "reconnecting")
				slog.Warn("binance discover failed, will retry (real feed only, no simulation)", "err", derr)
				select {
				case <-ctx.Done():
					return
				case <-time.After(5 * time.Second):
				}
			}
		}()
	}

	refreshUniverse := func(rctx context.Context) {
		feedMu.Lock()
		cur := bf
		feedMu.Unlock()
		if cur == nil {
			return
		}
		now := cfgMgr.Get()
		cur.SetConfig(now)
		dctx, cancel2 := context.WithTimeout(rctx, 15*time.Second)
		defer cancel2()
		if metas, err := cur.Discover(dctx); err == nil {
			eng.SetUniverse(metas)
			syms := make([]string, len(metas))
			for i, m := range metas {
				syms[i] = m.Symbol
			}
			seedCtx, seedCancel := context.WithTimeout(rctx, 40*time.Second)
			cur.SeedHistory(seedCtx, eng, syms)
			seedCancel()
			slog.Info("binance universe refreshed", "symbols", len(metas))
		} else {
			slog.Warn("universe refresh failed, keeping old pool", "err", err)
		}
	}
	srv.OnUniverseRefresh = refreshUniverse

	startWithRetry()

	// 看门狗：WS 断流 >25s 用 REST 低频补数；>90s 仍无数据则重连并重新发现。
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				feedMu.Lock()
				cfeed := bf
				cancelBin := bfCancel
				feedMu.Unlock()
				if cfeed == nil {
					continue
				}
				age := eng.LastTickAge()
				if age > 25*time.Second {
					slog.Warn("binance ws stale, polling REST prices", "age", age)
					cfeed.PollPricesOnce(ctx, nil, eng.OnTick)
				}
				if age > 90*time.Second {
					slog.Error("binance feed dead >90s, restarting real feed discovery")
					if cancelBin != nil {
						cancelBin()
					}
					feedMu.Lock()
					bf = nil
					bfCancel = nil
					feedMu.Unlock()
					startWithRetry()
				}
			}
		}
	}()

	// 监控池定期刷新（exchangeInfo 轮询节奏由配置控制）。
	go func() {
		for {
			secs := cfgMgr.Get().Market.RefreshIntervalSec
			if secs <= 0 {
				secs = 300
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(secs) * time.Second):
				refreshUniverse(ctx)
			}
		}
	}()

	var redisPub *store.RedisPublisher
	if addr := os.Getenv("REDIS_ADDR"); addr != "" {
		redisPub = store.NewRedisPublisher(addr)
		slog.Info("redis snapshot publisher enabled", "addr", addr)
	}
	if redisPub != nil {
		go func() {
			t := time.NewTicker(2 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					cur := cfgMgr.Get()
					payload, _ := json.Marshal(eng.Snapshots(time.Now(), cur.Strategy.VolumeSurgeWindowMin, mgr.HasPositionMap()))
					redisPub.Publish(ctx, payload)
				}
			}
		}()
	}

	// 策略循环：扫描快照 → 规则判定 → 冷却 → 落库/广播/下单。
	var sigSeq int64
	go func() {
		t := time.NewTicker(500 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				cur := cfgMgr.Get()
				if !cur.Strategy.Enabled || mgr.Halted() {
					continue
				}
				snaps := eng.Snapshots(now, cur.Strategy.VolumeSurgeWindowMin, mgr.HasPositionMap())
				for _, snap := range snaps {
					sig := strategy.Evaluate(snap, cur.Strategy)
					if sig == nil {
						continue
					}
					if cool, _ := eng.InCooldown(snap.Symbol, now); cool {
						continue
					}
					sig.ID = atomic.AddInt64(&sigSeq, 1)
					sig.TS = now
					eng.MarkTriggered(sig.Symbol, string(sig.Type), now.Add(cur.Strategy.Cooldown()))
					_ = st.AppendSignal(*sig)
					hub.BroadcastEvent("signal", *sig)
					slog.Info("signal triggered", "symbol", sig.Symbol, "type", sig.Type, "reason", sig.Reason)
					if nt != nil {
						nt.SendAsync("信号触发", sig.Symbol+" "+string(sig.Type)+" "+sig.Reason)
					}
					go func(s model.Signal) {
						if _, err := mgr.OpenFromSignal(ctx, s); err != nil {
							slog.Info("signal not executed", "symbol", s.Symbol, "err", err)
							hub.BroadcastEvent("signalRejected", map[string]any{"symbol": s.Symbol, "error": err.Error()})
						}
					}(*sig)
				}
			}
		}
	}()

	go func() {
		t := time.NewTicker(300 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				mgr.MonitorTick(ctx)
			}
		}
	}()

	go srv.StartSnapshotLoop(ctx)

	go func() {
		slog.Info("api server listening (echo)", "addr", cfg.Server.Addr, "feed", "binance(real)", "execMode", broker.Mode())
		if err := srv.Echo().Start(cfg.Server.Addr); err != nil && err != http.ErrServerClosed {
			slog.Error("echo server failed", "err", err)
			cancel()
		}
	}()

	<-ctx.Done()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	_ = srv.Echo().Shutdown(shutdownCtx)
	slog.Info("server stopped")
	return nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
