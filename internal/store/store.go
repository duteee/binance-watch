package store

import (
	"bufio"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"binance-trader/internal/model"
)

// Store 持久化接口：默认 JSONL 文件实现（零依赖单机可审计）。
// migrations/schema.sql 提供 Postgres 建表脚本，可按接口替换实现。
type Store interface {
	AppendOrder(o model.Order) error
	AppendSignal(s model.Signal) error
	AppendEvent(kind, msg string) error
	LoadRecentOrders(limit int) []model.Order
	LoadRecentSignals(limit int) []model.Signal
	Close() error
}

// StateStore 可选运行态快照持久化接口（FileStore 实现；重启恢复持仓、当日盈亏与熔断状态）。
type StateStore interface {
	LoadState() (*model.RuntimeState, error)
	SaveState(st model.RuntimeState) error
}

// AuditStore 可选复盘留痕持久化接口（FileStore 实现；持久化已平仓台账 trades.jsonl 与全链路决策审计 audit.jsonl）。
type AuditStore interface {
	AppendTrade(tr model.TradeRecord) error
	AppendAudit(ev model.AuditEvent) error
	LoadRecentTrades(limit int) []model.TradeRecord
	LoadRecentAudits(limit int) []model.AuditEvent
}

type FileStore struct {
	mu      sync.Mutex
	dir     string
	files   map[string]*os.File
	orders  []model.Order
	signals []model.Signal
	trades  []model.TradeRecord
	audits  []model.AuditEvent
}

func NewFileStore(dir string) (*FileStore, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	fs := &FileStore{dir: dir, files: map[string]*os.File{}}
	for _, name := range []string{"orders", "signals", "events", "trades", "audit"} {
		f, err := os.OpenFile(filepath.Join(dir, name+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return nil, err
		}
		fs.files[name] = f
	}
	fs.loadInitial()
	return fs, nil
}

func (fs *FileStore) loadInitial() {
	read := func(name string, fn func([]byte)) {
		f, err := os.Open(filepath.Join(fs.dir, name+".jsonl"))
		if err != nil {
			return
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1024*1024), 1024*1024)
		for sc.Scan() {
			fn(sc.Bytes())
		}
	}
	read("orders", func(b []byte) {
		var o model.Order
		if json.Unmarshal(b, &o) == nil {
			fs.orders = append(fs.orders, o)
		}
	})
	read("signals", func(b []byte) {
		var s model.Signal
		if json.Unmarshal(b, &s) == nil {
			fs.signals = append(fs.signals, s)
		}
	})
	read("trades", func(b []byte) {
		var tr model.TradeRecord
		if json.Unmarshal(b, &tr) == nil {
			fs.trades = append(fs.trades, tr)
		}
	})
	read("audit", func(b []byte) {
		var ev model.AuditEvent
		if json.Unmarshal(b, &ev) == nil {
			fs.audits = append(fs.audits, ev)
		}
	})
	if len(fs.orders) > 500 {
		fs.orders = fs.orders[len(fs.orders)-500:]
	}
	if len(fs.signals) > 500 {
		fs.signals = fs.signals[len(fs.signals)-500:]
	}
	if len(fs.trades) > 500 {
		fs.trades = fs.trades[len(fs.trades)-500:]
	}
	if len(fs.audits) > 1000 {
		fs.audits = fs.audits[len(fs.audits)-1000:]
	}
}

// appendLocked 编码后直写文件（O_APPEND）：已确认写入的流水在进程崩溃后可恢复读取。
// 旧实现经 bufio.Writer 且每条 Flush，缓冲层纯属摆设，现直写省一层。
func (fs *FileStore) appendLocked(kind string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f := fs.files[kind]
	if f == nil {
		return nil
	}
	_, err = f.Write(append(b, '\n'))
	return err
}

// trimAppend 追加一条并保持最近 maxRecent 条（orders/signals 最新在内存尾部的共用逻辑）。
func trimAppend[T any](s []T, v T) []T {
	const maxRecent = 2000
	s = append(s, v)
	if len(s) > maxRecent {
		s = s[len(s)-maxRecent:]
	}
	return s
}

func (fs *FileStore) AppendOrder(o model.Order) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.orders = trimAppend(fs.orders, o)
	if err := fs.appendLocked("orders", o); err != nil {
		slog.Error("store append order failed", "orderId", o.ID, "symbol", o.Symbol, "err", err)
		return err
	}
	return nil
}

func (fs *FileStore) AppendSignal(s model.Signal) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.signals = trimAppend(fs.signals, s)
	if err := fs.appendLocked("signals", s); err != nil {
		slog.Error("store append signal failed", "signalId", s.ID, "symbol", s.Symbol, "err", err)
		return err
	}
	return nil
}

type eventRec struct {
	Kind string    `json:"kind"`
	Msg  string    `json:"msg"`
	TS   time.Time `json:"ts"`
}

func (fs *FileStore) AppendEvent(kind, msg string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if err := fs.appendLocked("events", eventRec{Kind: kind, Msg: msg, TS: time.Now()}); err != nil {
		slog.Error("store append event failed", "kind", kind, "err", err)
		return err
	}
	return nil
}

// LoadRecentOrders 返回最近 limit 条订单，最新在前。
func (fs *FileStore) LoadRecentOrders(limit int) []model.Order {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if limit <= 0 || limit > len(fs.orders) {
		limit = len(fs.orders)
	}
	out := make([]model.Order, limit)
	src := fs.orders[len(fs.orders)-limit:]
	for i, o := range src {
		out[limit-1-i] = o
	}
	return out
}

func (fs *FileStore) LoadRecentSignals(limit int) []model.Signal {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return reversedSlice(fs.signals, limit)
}

func (fs *FileStore) AppendTrade(tr model.TradeRecord) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.trades = trimAppend(fs.trades, tr)
	if err := fs.appendLocked("trades", tr); err != nil {
		slog.Error("store append trade failed", "tradeId", tr.ID, "symbol", tr.Symbol, "err", err)
		return err
	}
	return nil
}

func (fs *FileStore) AppendAudit(ev model.AuditEvent) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.audits = trimAppend(fs.audits, ev)
	if err := fs.appendLocked("audit", ev); err != nil {
		slog.Error("store append audit failed", "auditId", ev.ID, "kind", ev.Kind, "err", err)
		return err
	}
	return nil
}

func (fs *FileStore) LoadRecentTrades(limit int) []model.TradeRecord {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return reversedSlice(fs.trades, limit)
}

func (fs *FileStore) LoadRecentAudits(limit int) []model.AuditEvent {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return reversedSlice(fs.audits, limit)
}

func reversedSlice[T any](src []T, limit int) []T {
	if limit <= 0 || limit > len(src) {
		limit = len(src)
	}
	out := make([]T, limit)
	tail := src[len(src)-limit:]
	for i, v := range tail {
		out[limit-1-i] = v
	}
	return out
}

func (fs *FileStore) Close() error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for _, f := range fs.files {
		_ = f.Close()
	}
	return nil
}

func (fs *FileStore) statePath() string { return filepath.Join(fs.dir, "state.json") }

func (fs *FileStore) LoadState() (*model.RuntimeState, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	b, err := os.ReadFile(fs.statePath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var st model.RuntimeState
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func (fs *FileStore) SaveState(st model.RuntimeState) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := fs.statePath() + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp, fs.statePath())
}
