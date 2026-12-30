package store

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

// RadarLog 在行情回调中只更新有界内存，持久化由后台批量完成。
type RadarLog struct {
	dir        string
	db         *sql.DB
	mu         sync.Mutex
	markets    map[string]*radarBuffer
	wake       chan struct{}
	stop, done chan struct{}
	closed     bool
}

type radarBuffer struct {
	rows    []model.RadarEvent
	queued  []model.RadarEvent // SQL awaits its own batch, independent of the display window
	dropped int
	pending int
	onDisk  int
	failed  bool
}

// A prolonged disk failure must not let public quote history consume all
// memory needed for the trading monitor. Never apply this limit to imports.
const maxRadarRetry = 16 * maxRecent

func newRadarLog() *RadarLog {
	return &RadarLog{markets: make(map[string]*radarBuffer),
		wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
}

func NewRadarLog(dataDir string) *RadarLog {
	l := newRadarLog()
	l.dir = filepath.Join(dataDir, "radar")
	files, err := os.ReadDir(l.dir)
	if err != nil && !os.IsNotExist(err) {
		slog.Warn("radar history unavailable", "err", err)
	}
	for _, entry := range files {
		u, ok := strings.CutSuffix(entry.Name(), ".jsonl")
		if !ok || !config.ValidUniverse(u) {
			continue
		}
		b := &radarBuffer{}
		l.markets[u] = b
		f, err := openLog(filepath.Join(l.dir, entry.Name()))
		if err == nil {
			err = loadRecent(f, &b.rows)
			_ = f.Close()
		}
		if err != nil {
			b.failed = true
			slog.Warn("radar replay failed", "market", u, "err", err)
		}
		b.onDisk = len(b.rows)
		if b.onDisk == maxRecent {
			// 回放只保留末尾的 maxRecent 行，文件本身可能更长。
			b.onDisk = 2 * maxRecent
		}
	}
	go l.run()
	return l
}

func (l *RadarLog) Record(ev model.RadarEvent) {
	if !config.ValidUniverse(ev.Universe) {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	b := l.markets[ev.Universe]
	if b == nil {
		b = &radarBuffer{}
		l.markets[ev.Universe] = b
	}
	ev.Tags = slices.Clone(ev.Tags)
	ev.Hits = slices.Clone(ev.Hits)
	b.rows = trimAppend(b.rows, ev)
	if l.db == nil {
		b.pending++
		return
	}
	if b.failed && len(b.queued) >= maxRadarRetry {
		b.dropped++
		return
	}
	b.queued = append(b.queued, ev)
	if len(b.queued) == maxRecent && !b.failed {
		select {
		case l.wake <- struct{}{}:
		default:
		}
	}
}

// Recent 每个市场仅返回最近 maxRecent 条记录，即使 SQLite 中保留了更长的历史。
func (l *RadarLog) Recent(universe string, limit int) ([]model.RadarEvent, bool) {
	l.mu.Lock()
	b := l.markets[universe]
	if b == nil {
		l.mu.Unlock()
		return []model.RadarEvent{}, false
	}
	rows, failed := reversedSlice(b.rows, limit), b.failed
	l.mu.Unlock()
	for i := range rows {
		rows[i].Tags = slices.Clone(rows[i].Tags)
		rows[i].Hits = slices.Clone(rows[i].Hits)
	}
	return rows, failed
}

func (l *RadarLog) Close() {
	l.mu.Lock()
	if !l.closed {
		l.closed = true
		close(l.stop)
	}
	l.mu.Unlock()
	<-l.done
}

func (l *RadarLog) run() {
	defer close(l.done)
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-l.stop:
			l.flush()
			return
		case <-l.wake:
			l.flush()
		case <-t.C:
			l.flush()
		}
	}
}

func (l *RadarLog) flush() {
	l.mu.Lock()
	markets := maps.Clone(l.markets)
	l.mu.Unlock()
	for u, b := range markets {
		if l.db != nil {
			l.flushSQLite(u, b)
			continue
		}
		l.mu.Lock()
		if b.pending == 0 {
			l.mu.Unlock()
			continue
		}
		// 常态仅追加新记录。超过两倍保留量或上次写失败时，原子替换为最近一批。
		compact := b.failed || b.pending > len(b.rows) || b.onDisk+b.pending > 2*maxRecent
		n := b.pending
		if compact {
			n = len(b.rows)
		}
		rows := slices.Clone(b.rows[len(b.rows)-n:])
		b.pending = 0
		l.mu.Unlock()

		err := l.write(u, rows, compact)
		l.mu.Lock()
		notify := err != nil && !b.failed
		b.failed = err != nil
		switch {
		case err != nil:
			b.pending = len(b.rows)
		case compact:
			b.onDisk = n
		default:
			b.onDisk += n
		}
		l.mu.Unlock()
		if notify {
			slog.Warn("radar persist failed, retrying", "market", u, "err", err)
		}
	}
}

func (l *RadarLog) write(u string, rows []model.RadarEvent, compact bool) error {
	if err := os.MkdirAll(l.dir, 0700); err != nil {
		return err
	}
	path := filepath.Join(l.dir, u+".jsonl")
	var f *os.File
	var err error
	if compact {
		f, err = os.OpenFile(path+".tmp", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	} else {
		f, err = openLog(path)
	}
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	for _, ev := range rows {
		if err = enc.Encode(ev); err != nil {
			break
		}
	}
	if err == nil {
		err = w.Flush()
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil && compact {
		err = os.Rename(path+".tmp", path)
	}
	return err
}
