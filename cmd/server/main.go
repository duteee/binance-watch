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

	// 只在策略目录读取成功且没有定义时播种。损坏的文件留待人工检查。
	stratStore, err := strategyx.NewFileStore("configs/strategies")
	if err != nil {
		return err
	}
	if existing, err := stratStore.List(); err != nil {
		slog.Warn("strategy files need attention", "err", err)
	} else if len(existing) == 0 {
		if err := stratStore.Create(strategyx.DefaultStrategy(cfg)); err != nil {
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

	feeds := newFeedRunner(cfgMgr, eng, mgr, srv)
	rebuildBroker := func() {
		nb := buildBroker()
		wallet.replace(ctx, mgr, cfgMgr.Get(), nb)
		srv.SetBroker(nb)
	}
	srv.OnUniverseSwitch = func(u string) error {
		if err := feeds.switchUniverse(u); err != nil {
			return err
		}
		rebuildBroker()
		slog.Info("universe switching", "universe", u)
		return nil
	}
	srv.OnUniverseRefresh = feeds.requestRefresh
	srv.OnExecutionSwitch = rebuildBroker

	var writers sync.WaitGroup
	var redisPub *store.RedisPublisher
	if addr := os.Getenv("REDIS_ADDR"); addr != "" {
		redisPub = store.NewRedisPublisher(addr)
		slog.Info("redis snapshot publisher enabled", "addr", addr)
	}
	if redisPub != nil {
		writers.Add(1)
		go func() {
			defer writers.Done()
			defer redisPub.Close()
			t := time.NewTicker(2 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					cur := cfgMgr.Get()
					payload, err := json.Marshal(eng.Snapshots(time.Now(), cur.Scanner.VolumeSurgeWindowMin, cur.ScannerWindows(), cur.VolatilityWindow(), mgr.HasPositionMap()))
					if err == nil {
						redisPub.Publish(ctx, payload)
					}
				}
			}
		}()
	}

	// 策略运行器：装载已启用策略在已收盘 bar 上评估（回测/实盘共用 strategyx 状态机），
	// 取代旧内联规则循环；内置默认策略行为与改造前等价。
	writers.Add(4)
	go func() { defer writers.Done(); feeds.run(ctx) }()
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

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
