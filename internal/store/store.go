package store

import (
	"bufio"
	"encoding/json"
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

type FileStore struct {
	mu      sync.Mutex
	dir     string
	files   map[string]*os.File
	writers map[string]*bufio.Writer
	orders  []model.Order
	signals []model.Signal
}

func NewFileStore(dir string) (*FileStore, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	fs := &FileStore{dir: dir, files: map[string]*os.File{}, writers: map[string]*bufio.Writer{}}
	for _, name := range []string{"orders", "signals", "events"} {
		f, err := os.OpenFile(filepath.Join(dir, name+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return nil, err
		}
		fs.files[name] = f
		fs.writers[name] = bufio.NewWriter(f)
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
	if len(fs.orders) > 500 {
		fs.orders = fs.orders[len(fs.orders)-500:]
	}
	if len(fs.signals) > 500 {
		fs.signals = fs.signals[len(fs.signals)-500:]
	}
}

func (fs *FileStore) appendLocked(kind string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	w := fs.writers[kind]
	if w == nil {
		return nil
	}
	if _, err := w.Write(append(b, '\n')); err != nil {
		return err
	}
	return w.Flush()
}

func (fs *FileStore) AppendOrder(o model.Order) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.orders = append(fs.orders, o)
	if len(fs.orders) > 2000 {
		fs.orders = fs.orders[len(fs.orders)-2000:]
	}
	return fs.appendLocked("orders", o)
}

func (fs *FileStore) AppendSignal(s model.Signal) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.signals = append(fs.signals, s)
	if len(fs.signals) > 2000 {
		fs.signals = fs.signals[len(fs.signals)-2000:]
	}
	return fs.appendLocked("signals", s)
}

type eventRec struct {
	Kind string    `json:"kind"`
	Msg  string    `json:"msg"`
	TS   time.Time `json:"ts"`
}

func (fs *FileStore) AppendEvent(kind, msg string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.appendLocked("events", eventRec{Kind: kind, Msg: msg, TS: time.Now()})
}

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
	if limit <= 0 || limit > len(fs.signals) {
		limit = len(fs.signals)
	}
	out := make([]model.Signal, limit)
	src := fs.signals[len(fs.signals)-limit:]
	for i, s := range src {
		out[limit-1-i] = s
	}
	return out
}

func (fs *FileStore) Close() error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for _, w := range fs.writers {
		_ = w.Flush()
	}
	for _, f := range fs.files {
		_ = f.Close()
	}
	return nil
}
