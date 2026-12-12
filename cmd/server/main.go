package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"binance-trader/internal/api"
	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/notify"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
)

func main() {
	api.InstallLogCapture() // JSON->stdout 照旧 + 旁路捕获进内存中枢（前端系统日志审查）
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

	// 执行通道装配：按当前市场与密钥状态构建；市场切换时以 buildBroker 重建。
	buildBroker := func() execution.Broker {
		bb := execution.NewBinanceBroker(cfgMgr.Get())
		if bb.Enabled() {
			slog.Warn("LIVE TRADING ENABLED: real orders will be placed on Binance")
			return bb
		}
		slog.Error("实盘未启用（liveTrading 或密钥缺失/当前市场不支持下单）：信号只记录不下单")
		return &execution.DisabledBroker{}
	}
	broker := buildBroker()

	var runnerRef *liveRunner
	mgr := execution.NewManager(cfgMgr.Get, eng, broker, st, nt, func(kind string, v any) {
		switch kind {
		case "order":
			hub.BroadcastEvent("order", v)
		case "position":
			hub.BroadcastEvent("positions", v)
		case "trade":
			hub.BroadcastEvent("trade", v)
		case "audit":
			hub.BroadcastEvent("audit", v)
		case "positionClosed":
			if runnerRef != nil {
				if sym, ok := v.(string); ok {
					runnerRef.OnPositionClosed(sym)
				}
			}
		case "status":
			hub.BroadcastEvent("statusPing", nil)
		}
	})

	srv := api.NewServer(cfgMgr, eng, mgr, st, hub, broker)
	cfgMgr.SetRuntime("binance")

	// 策略定义存储（JSON 文件）；目录为空时播种内置兼容策略（现行全局规则等价迁移），
	// 之后目录非空不再播种（用户删除内置策略即尊重其意愿）。
	stratStore, err := strategyx.NewFileStore("configs/strategies")
	if err != nil {
		return err
	}
	if existing, _ := stratStore.List(); len(existing) == 0 {
		if err := stratStore.Save(strategyx.DefaultStrategy(cfg)); err != nil {
			slog.Warn("seed builtin strategy failed", "err", err)
		} else {
			slog.Info("builtin strategy seeded", "id", strategyx.DefaultStrategyID)
		}
	}
	srv.SetStrategyStore(stratStore)
	runnerRef = newLiveRunner(eng, mgr, st, hub, nt, cfgMgr, stratStore)
	srv.SetActiveTargetsFunc(runnerRef.ActiveTargets)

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
		srv.SetKlinesFetcher(feed)
		srv.SetWeightFuncs(feed.Weight().Used, feed.Weight().Limit)
		slog.Info("binance feed starting", "symbols", len(metas), "universe", cfgMgr.Get().Market.Universe, "apiBase", cfgMgr.Get().Binance.APIBase, "wsBase", cfgMgr.Get().Binance.WSBase)
		// 先回填 65 分钟真实 K 线历史，再接实时流：5m/15m 与量比开箱即有真实数据。
		syms := symbolsOf(metas)
		seedCtx, seedCancel := context.WithTimeout(ctx, 90*time.Second)
		feed.SeedHistory(seedCtx, eng, syms)
		seedCancel()
		bctx, bc := context.WithCancel(ctx)
		feedMu.Lock()
		bfCancel = bc
		feedMu.Unlock()
		// 期权（bookmid）：无独立 ticker 流，以组合盘口中间价按 900ms 节流派生 Tick 保证价格序列连续；
		// U 本位期货已改走组合 @miniTicker（累计量可差分、流量约为全量 ticker 一半，不再经盘口派生；无买卖一，价差无数据）；
		// 现货/币本位同样有完整 ticker，不走此路（避免点位洪泛稀释成交量窗口）。
		bookMidLast := map[string]time.Time{}
		var bookMidMu sync.Mutex
		onBookFeed := func(sym string, bid, ask float64) {
			eng.OnBook(sym, bid, ask)
			u := cfgMgr.Get().Market.Universe
			if u != "options" {
				return
			}
			if bid <= 0 || ask <= 0 {
				return
			}
			now := time.Now()
			bookMidMu.Lock()
			if last, ok := bookMidLast[sym]; ok && now.Sub(last) < 900*time.Millisecond {
				bookMidMu.Unlock()
				return
			}
			bookMidLast[sym] = now
			bookMidMu.Unlock()
			eng.OnTick(model.Tick{Symbol: sym, Price: (bid + ask) / 2, Bid: bid, Ask: ask, TS: now})
		}

		go feed.RunWS(bctx, eng.OnTick, onBookFeed, func() []string {
			return symbolsOf(eng.Metas())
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
			syms := symbolsOf(metas)
			seedCtx, seedCancel := context.WithTimeout(rctx, 90*time.Second)
			cur.SeedHistory(seedCtx, eng, syms)
			seedCancel()
			slog.Info("binance universe refreshed", "symbols", len(metas))
		} else {
			slog.Warn("universe refresh failed, keeping old pool", "err", err)
		}
	}
	srv.OnUniverseSwitch = func(u string) error {
		if !config.ValidUniverse(u) {
			return fmt.Errorf("unsupported universe %q", u)
		}
		feedMu.Lock()
		cancelOld := bfCancel
		bf = nil
		bfCancel = nil
		feedMu.Unlock()
		if cancelOld != nil {
			cancelOld()
		}
		if err := cfgMgr.SetUniverseRuntime(u); err != nil {
			return err
		}
		// 热更新过滤配置与权重上限（新 feed 在 startWithRetry 中按新配置构建，此处同步已存在 feed 以防竞态）。
		slog.Info("universe switching", "universe", u)
		nb := buildBroker()
		mgr.SetBroker(nb)
		srv.SetBroker(nb)
		srv.SetFeed("binance", "connecting")
		startWithRetry()
		return nil
	}
	srv.OnUniverseRefresh = refreshUniverse
	srv.OnExecutionSwitch = func() {
		nb := buildBroker()
		mgr.SetBroker(nb)
		srv.SetBroker(nb)
		slog.Info("execution broker rebuilt after config change", "mode", nb.Mode())
	}

	startWithRetry()

	// 看门狗：WS 无 tick 超 25 秒用 REST 低频补数（全量最新价）；超 90 秒仍无数据判定连接假死，
	// 取消并重新发现重连。阈值留足正常抖动缓冲（全市场流正常每秒到达）。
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
					payload, _ := json.Marshal(eng.Snapshots(time.Now(), cur.Scanner.VolumeSurgeWindowMin, cur.ScannerWindows(), cur.VolatilityWindow(), mgr.HasPositionMap()))
					redisPub.Publish(ctx, payload)
				}
			}
		}()
	}

	// 策略运行器：装载已启用策略在已收盘 bar 上评估（回测/实盘共用 strategyx 状态机），
	// 取代旧内联规则循环；内置默认策略行为与改造前等价。
	go runnerRef.run(ctx)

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

	// 实盘交易所持仓对账（每 30 秒）：清理已在交易所侧成交但本地未感知的幽灵持仓
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				rctx, rcancel := context.WithTimeout(ctx, 10*time.Second)
				mgr.Reconcile(rctx)
				rcancel()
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
	// 优雅停机顺序：HTTP 服务先关（Echo Shutdown），store 由 defer 关闭并刷盘。
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	_ = srv.Echo().Shutdown(shutdownCtx)
	slog.Info("server stopped")
	return nil
}

// symbolsOf 提取元数据列表的币种代码（启动/刷新/订阅指纹共用，原三处手写循环）。
func symbolsOf(metas []model.SymbolMeta) []string {
	out := make([]string, len(metas))
	for i, m := range metas {
		out[i] = m.Symbol
	}
	return out
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
