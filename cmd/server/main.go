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
	pairFile := flag.String("pairs", "", "旧实盘账本的退出配置，仅与 -pair-live 同用，无法开仓")
	pairLive := flag.Bool("pair-live", false, "只允许核对和退出既有真实配对持仓，无法开仓")
	flag.Parse()

	if *pairFile != "" && !*pairLive {
		return fmt.Errorf("配对预筛和模拟策略已移除，请移除旧 -pairs 参数")
	}
	cfgMgr, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	cfg := cfgMgr.Get()
	if proxy, err := cfg.MarketProxy(); err != nil {
		return err
	} else if proxy != nil {
		if *pairLive {
			return fmt.Errorf("行情代理仅支持只读监控模式")
		}
		slog.Info("公开行情和通知仅代理外网请求", "scheme", proxy.Scheme)
	}
	if *pairLive && (*pairFile == "" || cfg.Binance.LiveTrading || os.Getenv("BT_CONTROL_TOKEN") == "") {
		return fmt.Errorf("存量实盘退出需原配置、控制令牌且单市场实盘关闭")
	}
	if cfg.Market.Feed == "" {
		cfg.Market.Feed = "binance"
	}

	writer, err := store.LockWriter("data")
	if err != nil {
		return err
	}
	defer writer.Close()
	st, err := store.NewFileStore("data")
	if err != nil {
		return err
	}
	defer st.Close()

	eng := market.NewEngine()
	hub := api.NewHub()
	nt := notify.New(cfg.Notify.WebhookURL, cfg.PublicTransport())

	// 执行通道装配：按当前市场与密钥状态构建；市场切换时以 buildBroker 重建。
	buildBroker := func() execution.Broker {
		bb := execution.NewBinanceBroker(cfgMgr.Get())
		if bb.Enabled() && os.Getenv("BT_CONTROL_TOKEN") != "" {
			slog.Warn("LIVE TRADING ENABLED: real orders will be placed on Binance")
			return bb
		}
		slog.Error("实盘未启用（须启用 liveTrading、配置控制令牌和交易凭据且市场受支持）：信号只记录不下单")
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
	srv.Echo().Use(api.ControlAccess(os.Getenv("BT_CONTROL_TOKEN"), cfg.Binance.LiveTrading || *pairLive))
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
	var wallet watcher
	wallet.replace(ctx, mgr, cfgMgr.Get(), broker)
	defer wallet.stop()
	stopPairs, err := startPairs(ctx, *pairFile, *pairLive, cfgMgr.Get(), mgr, srv)
	if err != nil {
		return err
	}
	defer stopPairs()
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-sigCh:
		}
		slog.Info("shutdown signal received")
		cancel()
	}()

	var feedMu sync.RWMutex
	var bf *market.BinanceFeed
	var bfCancel context.CancelFunc
	// Old REST responses, seeds or WS callbacks can arrive after switching
	// markets. Only the feed still registered here may update the engine.
	guard := func(feed *market.BinanceFeed) activeFeed {
		return activeFeed{Engine: eng, apply: func(f func()) {
			feedMu.RLock()
			defer feedMu.RUnlock()
			if feed == bf {
				f()
			}
		}}
	}

	startBinance := func(feed *market.BinanceFeed, metas []model.SymbolMeta, universe string) {
		feedMu.Lock()
		if bf != nil || cfgMgr.Get().Market.Universe != universe {
			feedMu.Unlock()
			slog.Warn("duplicate binance feed start ignored")
			return
		}
		bf = feed
		bctx, bc := context.WithCancel(ctx)
		bfCancel = bc
		target := guard(feed)
		eng.SetUniverse(keepHeld(metas, eng, mgr))
		srv.SetFeed("binance", "connecting")
		srv.SetKlinesFetcher(feed)
		srv.SetWeightFuncs(feed.Weight().Used, feed.Weight().Limit)
		feedMu.Unlock()
		slog.Info("binance feed starting", "symbols", len(metas), "universe", cfgMgr.Get().Market.Universe, "apiBase", cfgMgr.Get().Binance.APIBase, "wsBase", cfgMgr.Get().Binance.WSBase)
		// 先回填 65 分钟真实 K 线历史，再接实时流：5m/15m 与量比开箱即有真实数据。
		syms := symbolsOf(metas)
		seedCtx, seedCancel := context.WithTimeout(bctx, 90*time.Second)
		feed.SeedHistory(seedCtx, target, syms)
		seedCancel()
		if bctx.Err() != nil {
			return
		}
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

		go feed.RunWS(bctx, target.OnTick, func(sym string, bid, ask float64) { target.apply(func() { onBookFeed(sym, bid, ask) }) }, func() []string {
			return symbolsOf(eng.Metas())
		}, func(s string) { target.apply(func() { srv.SetFeed("binance", s) }) })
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
				source := cfgMgr.Get()
				probe := market.NewBinanceFeed(source)
				dctx, cancel2 := context.WithTimeout(ctx, 15*time.Second)
				metas, derr := probe.Discover(dctx)
				cancel2()
				if derr == nil && len(metas) > 0 {
					startBinance(probe, metas, source.Market.Universe)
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
		if cur != nil {
			cur.SetConfig(cfgMgr.Get())
		}
		feedMu.Unlock()
		if cur == nil {
			return
		}
		target := guard(cur)
		dctx, cancel2 := context.WithTimeout(rctx, 15*time.Second)
		defer cancel2()
		if metas, err := cur.Discover(dctx); err == nil {
			target.apply(func() { eng.SetUniverse(keepHeld(metas, eng, mgr)) })
			syms := symbolsOf(metas)
			seedCtx, seedCancel := context.WithTimeout(rctx, 90*time.Second)
			cur.SeedHistory(seedCtx, target, syms)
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
		if err := cfgMgr.SetUniverseRuntime(u); err != nil {
			feedMu.Unlock()
			return err
		}
		cancelOld := bfCancel
		bf = nil
		bfCancel = nil
		eng.SetUniverse(nil)
		srv.SetKlinesFetcher(nil)
		feedMu.Unlock()
		if cancelOld != nil {
			cancelOld()
		}
		slog.Info("universe switching", "universe", u)
		nb := buildBroker()
		wallet.replace(ctx, mgr, cfgMgr.Get(), nb)
		srv.SetBroker(nb)
		srv.SetFeed("binance", "connecting")
		startWithRetry()
		return nil
	}
	srv.OnUniverseRefresh = refreshUniverse
	srv.OnExecutionSwitch = func() {
		nb := buildBroker()
		wallet.replace(ctx, mgr, cfgMgr.Get(), nb)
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
					cfeed.PollPricesOnce(ctx, nil, guard(cfeed).OnTick)
				}
				if age > 90*time.Second {
					slog.Error("binance feed dead >90s, restarting real feed discovery")
					if cancelBin != nil {
						cancelBin()
					}
					feedMu.Lock()
					if bf != cfeed {
						feedMu.Unlock()
						continue
					}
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
	var writers sync.WaitGroup
	writers.Add(3)
	go func() { defer writers.Done(); runnerRef.run(ctx) }()

	go func() {
		defer writers.Done()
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

	// 启动和定时对账，未知状态一律保留
	go func() {
		defer writers.Done()
		startup, done := context.WithTimeout(ctx, 10*time.Second)
		mgr.Reconcile(startup)
		done()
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
	writers.Wait()
	slog.Info("server stopped")
	return nil
}

type activeFeed struct {
	*market.Engine
	apply func(func())
}

func (a activeFeed) SeedCandle(sym string, c model.Candle) {
	a.apply(func() { a.Engine.SeedCandle(sym, c) })
}
func (a activeFeed) SeedPoint(sym string, p model.Point) {
	a.apply(func() { a.Engine.SeedPoint(sym, p) })
}
func (a activeFeed) OnTick(t model.Tick) { a.apply(func() { a.Engine.OnTick(t) }) }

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

// Watch positions even when a volume-band or whitelist change removes a symbol.
func keepHeld(metas []model.SymbolMeta, eng *market.Engine, mgr *execution.Manager) []model.SymbolMeta {
	seen := map[string]bool{}
	for _, m := range metas {
		seen[m.Symbol] = true
	}
	for _, p := range mgr.Positions() {
		if seen[p.Symbol] {
			continue
		}
		meta, ok := eng.Meta(p.Symbol)
		if !ok {
			meta = model.SymbolMeta{Symbol: p.Symbol, TickSize: p.TickSize}
		}
		metas = append(metas, meta)
	}
	return metas
}
