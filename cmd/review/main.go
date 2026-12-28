// Command review runs a loopback-only UI against an isolated temporary ledger.
// Exit-only fault drills use an isolated fixture. There is no live broker.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"binance-trader/frontend"
	"binance-trader/internal/api"
	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	port := flag.Int("port", 8181, "loopback HTTP port")
	flag.Parse()
	ui, err := frontend.Dist()
	if err != nil {
		return err
	}
	if _, err := fs.Stat(ui, "index.html"); err != nil {
		return fmt.Errorf("请先运行 npm --prefix frontend run build")
	}
	dir, err := os.MkdirTemp("", "binance-review-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	st, err := store.NewFileStore(dir)
	if err != nil {
		return err
	}
	defer st.Close()
	strategies, err := strategyx.NewFileStore(filepath.Join(dir, "strategies"))
	if err != nil {
		return err
	}
	cfg := config.NewOffline()
	engine, broker := market.NewEngine(), &execution.DisabledBroker{}
	mgr := execution.NewManager(cfg.Get, engine, broker, st, nil, nil)
	server := api.NewServer(cfg, engine, mgr, st, api.NewHub(), broker)
	defer server.StopCommands()
	server.SetFeed("offline", "offline")
	server.SetStrategyStore(strategies)
	server.Echo().Use(api.ControlAccess("", false))
	server.Echo().StaticFS("/", ui)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	go server.StartSnapshotLoop(ctx)
	go func() {
		<-ctx.Done()
		shutdown, done := context.WithTimeout(context.Background(), 3*time.Second)
		defer done()
		server.Echo().Shutdown(shutdown)
	}()
	addr := fmt.Sprintf("127.0.0.1:%d", *port)
	log.Printf("离线风控演练 http://%s/#risk", addr)
	err = server.Echo().Start(addr)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
