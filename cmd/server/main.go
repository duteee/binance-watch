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
	"binance-trader/internal/control"
	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/modelsignal"
	"binance-trader/internal/monitoring"
	"binance-trader/internal/notify"
	"binance-trader/internal/portfolios"
	"binance-trader/internal/review"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
	"binance-trader/internal/trading"
	"binance-trader/internal/universehistory"
)

func main() {
	api.InstallLogCapture() // JSON->stdout 照旧 + 旁路捕获进内存中枢（前端系统日志审查）
	if err := run(os.Args[1:]...); err != nil && err != flag.ErrHelp {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(args ...string) error {
	flags := flag.NewFlagSet("binance-trader", flag.ContinueOnError)
	cfgPath := flags.String("config", envOr("BT_CONFIG", "configs/config.json"), "config file path")
	pairFile := flags.String("pairs", "", "旧实盘账本的退出配置，仅与 -pair-live 同用，无法开仓")
	pairLive := flags.Bool("pair-live", false, "只允许核对和退出既有真实配对持仓，无法开仓")
	restorePath := flags.String("restore-db", "", "离线恢复已验证的 SQLite 备份，恢复完毕即退出")
	migrateOnly := flags.Bool("migrate-only", false, "迁移现有文件并校验数据库，不启动网络和执行器")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("无效的启动参数，请使用 -help 查看用法")
	}
	if *restorePath != "" {
		if *migrateOnly {
			return fmt.Errorf("恢复和迁移需分别执行")
		}
		return store.RestoreSQLite("data", *restorePath)
	}

	if *pairFile != "" && !*pairLive {
		return fmt.Errorf("配对预筛和模拟策略已移除，请移除旧 -pairs 参数")
	}
	cfgMgr, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	cfg := cfgMgr.Get()
	redisAddr := os.Getenv("REDIS_ADDR")
	if *migrateOnly {
		redisAddr = ""
	}
	redisPub, err := prepareNetwork(cfg, *pairLive, redisAddr)
	if err != nil {
		return err
	}
	if *pairLive && (*pairFile == "" || cfg.Binance.LiveTrading) {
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
	db, err := store.OpenSQLite("data")
	if err != nil {
		return fmt.Errorf("打开 SQLite 账本失败，%w", err)
	}
	defer db.Close()
	auth, err := control.Open(db.SQL())
	if err != nil {
		return fmt.Errorf("加载操作授权失败，%w", err)
	}
	cfgMgr.BindPermissions(auth.Apply)
	cfg = cfgMgr.Get()
	multi := trading.Enabled(cfg) && !*pairLive
	if *pairLive && (!auth.Configured() || cfg.Binance.LiveTrading) {
		return fmt.Errorf("存量实盘退出需要操作授权，且需关闭实盘准入")
	}
	if cfg.Binance.LiveTrading && cfg.Binance.MultiMarket {
		if err = cfg.Network().CheckPrivate(trading.LivePrivateHosts(cfg.Binance.PortfolioMargin)...); err != nil {
			return err
		}
	}
	if !multi {
		if err = portfolios.CheckOtherLive(db, ""); err != nil {
			return err
		}
	}
	var st store.Store
	var accounts *portfolios.Manager
	var stratStore *strategyx.SQLiteStore

	eng := market.NewEngine()
	hub := api.NewHub()
	nt := notify.New(cfg.Notify.WebhookURL, cfg.PublicTransport())

	// 执行通道装配：按当前市场与密钥状态构建；市场切换时以 buildBroker 重建。
	buildBroker := func() execution.Broker {
		if multi || *pairLive || *migrateOnly {
			return &execution.DisabledBroker{}
		}
		bb := execution.NewBinanceBroker(cfgMgr.Get())
		if bb.Enabled() && auth.Configured() {
			slog.Warn("LIVE TRADING ENABLED: real orders will be placed on Binance")
			if !auth.Permissions("legacy").AutoTrade {
				slog.Warn("单市场自动开仓已关闭，手动交易和已有仓位的退出仍可执行")
			}
			return bb
		}
		slog.Error("单市场实盘未启用，请检查 liveTrading、控制令牌、交易凭据和与市场对应的官方 API 地址")
		return &execution.DisabledBroker{}
	}
	broker := buildBroker()

	runners := &accountRunners{hub: hub, exposureChanges: make(chan struct{}, 1)}
	var mgr strategyManager
	var legacy *execution.Manager
	if multi {
		if *migrateOnly {
			accounts, err = portfolios.OpenForMigration(db, "data", "configs/strategies", cfgMgr.Get)
		} else {
			accounts, err = portfolios.Open(db, "data", "configs/strategies", cfgMgr.Get, nil, func(symbol string) bool {
				meta, ok := eng.Meta(symbol)
				return ok && !meta.ExitOnly
			})
		}
		if err != nil {
			return err
		}
		runners.accounts = accounts
		accounts.SetEmitter(runners.emit)
		session := accounts.Active()
		// Resolve desks/journals from the running set. Never retain the first
		// account's signed adapter in a long-lived legacy fallback.
		stratStore = session.Strategies
		slog.Info("多市场交易通道", "mode", session.Mode, "account", session.ID)
	} else {
		st = db.Account("legacy")
		stratStore, err = strategyx.NewSQLiteStore(db.SQL(), "configs/strategies", "legacy")
		if err != nil {
			return err
		}
		legacy = execution.NewManager(cfgMgr.Get, eng, broker, st, nt, func(kind string, data any) { runners.emit("legacy", kind, data) })
		mgr = legacy
	}
	if empty, err := stratStore.EmptyHistory(); err != nil {
		return err
	} else if empty {
		starter := strategyx.DefaultStrategy(cfg)
		starter.Enabled = false
		if err = stratStore.Create(starter); err != nil {
			return err
		}
	}
	// Public history is shared by all accounts. Import the old per-mode
	// archives before the first backup and before any live subscription.
	radarLog, err := store.NewSQLiteRadarLog(db.SQL(), "data")
	if err != nil {
		return fmt.Errorf("雷达历史初始化失败，%w", err)
	}
	defer radarLog.Close()
	poolHistory, err := universehistory.NewSQLite(db.SQL(), "data")
	if err != nil {
		return fmt.Errorf("监控池历史初始化失败，%w", err)
	}
	defer poolHistory.Close()
	srv := api.NewServer(cfgMgr, eng, mgr, st, hub, broker)
	modelStore, err := modelsignal.New(db.SQL())
	if err != nil {
		return fmt.Errorf("模型授权初始化失败，%w", err)
	}
	modelStore.OnSignal(runners.modelSignal)
	srv.SetModelSignals(modelStore)
	srv.SetControl(auth, cfg.Binance.LiveTrading || cfg.Execution.Mode == trading.Demo || *pairLive)
	cfgMgr.SetRuntime("binance")

	if multi {
		if err = srv.SetAccounts(accounts); err != nil {
			return err
		}
	} else {
		srv.SetStrategyStore(stratStore)
		if err = srv.SetLegacyBacktests(db.SQL()); err != nil {
			return err
		}
	}
	if *migrateOnly {
		srv.StopCommands()
		path, err := db.Backup()
		if err != nil {
			return err
		}
		slog.Info("数据迁移与校验备份完成，未启动交易服务", "backup", path)
		return nil
	}
	srv.SetActiveTargetsFunc(runners.currentTargets)

	// Do not replay the outbox during migration. A broken notification
	// configuration must not prevent management of existing positions.
	notifications, notifyErr := notify.OpenManaged(db.SQL(), cfg.PublicTransport(), "data")
	if notifyErr != nil {
		slog.Error("外部通知已停用", "reason", notifyErr)
	}
	defer notifications.Close()
	srv.SetNotifications(notifications)
	runners.notifications = notifications
	runners.legacyMode = func() string { return srv.CurrentBroker().Mode() }
	if notifications != nil {
		db.SetJournalAnnotator(runners.journalAnnotation)
		defer db.SetJournalAnnotator(nil)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wallet watcher
	if !multi {
		wallet.replace(ctx, legacy, cfgMgr.Get(), broker)
	}
	defer wallet.stop()
	feeds := newFeedRunner(cfgMgr, eng, mgr, srv)
	stopPairs, err := startPairs(ctx, *pairFile, *pairLive, cfgMgr.Get(), legacy, srv, feeds.traffic)
	if err != nil {
		return err
	}
	defer stopPairs()
	if !multi {
		if err = portfolios.RecordLegacyStartup(db); err != nil {
			return err
		}
	}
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

	feeds.clocks = runners
	if multi {
		feeds.running = accounts.Running
	}
	feeds.recordRadar = radarLog.Record
	srv.SetRadarLog(radarLog)
	feeds.history = poolHistory
	srv.SetPoolHistory(poolHistory)
	if ranges, err := review.Load("data"); err != nil {
		slog.Warn("复盘行情读取失败，历史缺失记录仅按开平价估计", "err", err)
	} else {
		srv.SetReviewRanges(ranges)
	}

	rebuildBroker := func() {
		if multi {
			return
		}
		nb := buildBroker()
		wallet.replace(ctx, legacy, cfgMgr.Get(), nb)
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
	srv.OnRadarUpdate = feeds.updateRadar
	srv.OnSubscriptionsUpdate = feeds.requestBookUpdate
	srv.MarketSubscriptions = func(id string) any { return feeds.subscriptionStatus(id) }
	srv.OnExecutionSwitch = rebuildBroker

	var writers sync.WaitGroup
	writers.Add(1)
	go func() {
		defer writers.Done()
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			if err := db.BackupDaily(); err != nil {
				slog.Error("SQLite 每日备份失败", "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	if redisPub != nil {
		slog.Info("redis snapshot publisher enabled")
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
					// Redis has no terminal selector or account revision. Do not
					// send account positions or private signal marks to this feed.
					var held map[string]bool
					if !multi {
						held = mgr.HasPositionMap()
					}
					payload, err := json.Marshal(eng.LiveSnapshots(time.Now(), cur.Scanner.VolumeSurgeWindowMin, cur.ScannerWindows(), cur.VolatilityWindow(), held))
					if err == nil {
						redisPub.Publish(ctx, payload)
					}
				}
			}
		}()
	}

	// 每个账户独立管理策略会话，主周期收盘和显式事件共用后端执行通道。
	writers.Add(1)
	go func() { defer writers.Done(); feeds.run(ctx) }()
	if multi {
		writers.Add(1)
		go func() { defer writers.Done(); runners.backgroundFeeds(ctx, cfgMgr, feeds.traffic) }()
		accounts.Start(func(session *portfolios.Session) func() {
			r := newLiveRunner(eng, session.Desk, session.Journal, hub, nt, cfgMgr, session.Strategies)
			r.marketSource = feeds.strategySource
			r.bookChanges = feeds.bookChanges
			return runners.start(ctx, session, r)
		})
	} else {
		r := newLiveRunner(eng, mgr, st, hub, nt, cfgMgr, stratStore)
		r.publish = func(kind string, data any) { runners.emit("legacy", kind, data) }
		r.marketSource = feeds.strategySource
		runners.byID.Store("legacy", r)
		writers.Add(3)
		go func() { defer writers.Done(); r.run(ctx) }()
		go func() {
			defer writers.Done()
			t := time.NewTicker(300 * time.Millisecond)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					legacy.MonitorTick(ctx)
				}
			}
		}()

		// 启动和定时对账，未知状态一律保留
		go func() {
			defer writers.Done()
			startup, done := context.WithTimeout(ctx, 10*time.Second)
			legacy.Reconcile(startup)
			done()
			t := time.NewTicker(30 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					rctx, rcancel := context.WithTimeout(ctx, 10*time.Second)
					legacy.Reconcile(rctx)
					rcancel()
				}
			}
		}()

	}
	writers.Add(1)
	go func() {
		defer writers.Done()
		watch := newActivityWatch(notifications)
		monitoring.RunAll(ctx, func() ([]model.Status, bool) {
			status, ok := srv.MonitoringAccounts()
			if ok {
				watch.observe(status)
			}
			return status, ok
		})
	}()
	writers.Add(1)
	go func() { defer writers.Done(); srv.StartSnapshotLoop(ctx) }()

	go func() {
		mode := broker.Mode()
		if multi {
			mode = accounts.Active().Mode
		}
		slog.Info("api server listening (echo)", "addr", cfg.Server.Addr, "feed", "binance(real)", "execMode", mode)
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
	srv.StopCommands()
	if multi {
		accounts.Close()
	}
	writers.Wait()
	if runner, ok := runners.byID.Load("legacy"); ok {
		runner.(*liveRunner).drainSettledMemory()
	}
	slog.Info("server stopped")
	return nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
