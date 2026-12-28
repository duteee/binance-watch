// Package universehistory 只记录公开行情监控池的成员和有效时间，不保存账户、订单或行情价格。
package universehistory

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

type interval struct {
	market string
	pool   strategyx.PoolSnapshot
}

// Store 每次只跟踪一个活动市场。只在已实际观察到的区间结束后落盘，
// 定期把活动区间切段。宕机后最多遗失末段，不能把停机时间误当作在池。
type Store struct {
	dir     string
	db      *sql.DB
	now     func() time.Time
	mu      sync.Mutex
	active  interval
	pending []interval
	dropped int
	closed  bool
	wake    chan struct{}
	done    chan struct{}
	disk    sync.Mutex
	last    interval // 仅归档线程访问
}

func New(dataDir string) *Store {
	return newStore(dataDir, time.Now)
}

func newStore(dataDir string, now func() time.Time) *Store {
	return startStore(filepath.Join(dataDir, "universe-history"), nil, now)
}

func startStore(dir string, db *sql.DB, now func() time.Time) *Store {
	s := &Store{
		dir: dir, db: db, now: now,
		wake: make(chan struct{}, 1), done: make(chan struct{}),
	}
	go s.run()
	return s
}

func ceilSecond(t time.Time) int64 {
	if t.Nanosecond() != 0 {
		return t.Unix() + 1
	}
	return t.Unix()
}

// Observe 在行情引擎已替换池后调用。完整发现才能开启区间或延长有效期。
// 在线修改过滤器只能缩小当前池，不能据此将尚未发现的市场记为空池。
func (s *Store) Observe(cfg config.MarketConfig, metas []model.SymbolMeta, discovered bool) {
	if s == nil || !config.ValidUniverse(cfg.Universe) {
		return
	}
	pool := strategyx.PoolSnapshot{Symbols: make([]string, 0, len(metas))}
	for _, meta := range metas {
		if meta.ExitOnly {
			pool.Excluded = append(pool.Excluded, meta.Symbol)
		} else {
			pool.Symbols = append(pool.Symbols, meta.Symbol)
		}
	}
	slices.Sort(pool.Symbols)
	slices.Sort(pool.Excluded)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	at := ceilSecond(s.now())
	pool.At = at
	if discovered {
		period := cfg.RefreshIntervalSec
		if period <= 0 {
			period = 300
		}
		// 预留一次发现失败后的重试、行情预热和 REST 请求时间。过期后等待再次成功发现。
		pool.Until = at + 2*int64(min(period, 86400)) + 120
	} else {
		if s.active.market != cfg.Universe || s.active.pool.Until <= at {
			return
		}
		pool.Until = s.active.pool.Until
	}
	s.cut(at)
	s.active = interval{cfg.Universe, pool}
}

// Detach 结束当前市场的记录。下个市场需等待实际发现完成。
func (s *Store) Detach() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cut(ceilSecond(s.now()))
	s.active = interval{}
}

func (s *Store) Close() {
	s.mu.Lock()
	if !s.closed {
		s.cut(ceilSecond(s.now()))
		s.active = interval{}
		s.closed = true
		s.notify()
	}
	s.mu.Unlock()
	<-s.done
}

func (s *Store) notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// 调用方持有 mu。不可在此做文件 IO 或等待慢盘。
func (s *Store) cut(at int64) {
	item := s.active
	item.pool.Until = min(at, item.pool.Until)
	if item.pool.At >= item.pool.Until {
		return
	}
	s.active.pool.At = item.pool.Until
	if len(s.pending) < 256 {
		s.pending = append(s.pending, item)
	} else {
		s.dropped++
	}
	s.notify()
}

func (s *Store) run() {
	defer close(s.done)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-s.wake:
		case <-ticker.C:
			s.mu.Lock()
			s.cut(ceilSecond(s.now()))
			s.mu.Unlock()
		}
		// Range 也用同一把 disk 锁，确保一个区间只会出现在队列或文件的一处。
		s.disk.Lock()
		s.mu.Lock()
		jobs, dropped, closed := s.pending, s.dropped, s.closed
		s.pending, s.dropped = nil, 0
		s.mu.Unlock()
		if dropped > 0 {
			slog.Warn("监控池历史队列已满，未保存区间保留为空缺", "count", dropped)
		}
		for _, item := range jobs {
			if err := s.appendInterval(item); err != nil {
				s.last = interval{}
				slog.Warn("写入监控池历史失败，未保存区间保留为空缺", "universe", item.market, "err", err)
			}
		}
		s.disk.Unlock()
		if closed {
			return
		}
	}
}

func samePool(a, b strategyx.PoolSnapshot) bool {
	return a.Unknown == b.Unknown && slices.Equal(a.Symbols, b.Symbols) && slices.Equal(a.Excluded, b.Excluded)
}

// 每个 UTC 日文件可独立读取。成员没有变化时只记录已确认区间的延伸。
type record struct {
	At       int64    `json:"at"`
	Until    int64    `json:"until"`
	Symbols  []string `json:"symbols"`
	Excluded []string `json:"excluded,omitempty"`
	Repeat   bool     `json:"repeat,omitempty"`
	Unknown  bool     `json:"unknown,omitempty"`
}

func day(ts int64) string { return time.Unix(ts, 0).UTC().Format(time.DateOnly) }

func (s *Store) appendInterval(item interval) error {
	if s.db != nil {
		return s.appendSQLite(item)
	}
	dir := filepath.Join(s.dir, item.market)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	for p := item.pool; p.At < p.Until; {
		through := min(p.Until, (p.At/86400+1)*86400)
		row := record{At: p.At, Until: through}
		if s.last.market == item.market && s.last.pool.Until == p.At && p.At%86400 != 0 && samePool(s.last.pool, p) {
			row.Repeat = true
		} else {
			row.Symbols, row.Excluded = p.Symbols, p.Excluded
		}
		f, err := os.OpenFile(filepath.Join(dir, day(p.At)+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		if err = errors.Join(json.NewEncoder(f).Encode(row), f.Close()); err != nil {
			return err
		}
		s.last = item
		s.last.pool.Until = through
		p.At = through
	}
	return nil
}

// Range 按 UTC 收盘时间（秒）返回与 [from,to] 相交的有效区间。
// 缺少记录的时间不作任何推断。已知空池用有时间范围的空 Symbols 返回。
func (s *Store) Range(universe string, from, to int64) ([]strategyx.PoolSnapshot, error) {
	return s.read(universe, from, to, false)
}

// Info 只读首末日期及尚未落盘的记录。首尾之间仍可能有未观察到的时间段。
func (s *Store) Info(universe string) (first, last int64, err error) {
	rows, err := s.read(universe, 0, 0, true)
	if err != nil || len(rows) == 0 {
		return 0, 0, err
	}
	return rows[0].At, rows[len(rows)-1].Until - 1, nil
}

func (s *Store) read(universe string, from, to int64, edgesOnly bool) ([]strategyx.PoolSnapshot, error) {
	if !config.ValidUniverse(universe) || from < 0 || to < 0 || to != 0 && to < from {
		return nil, fmt.Errorf("监控池市场或查询时间无效")
	}
	s.disk.Lock()
	defer s.disk.Unlock()
	s.mu.Lock()
	now := s.now().Unix()
	tail := slices.Clone(s.pending)
	current := s.active
	current.pool.Until = min(current.pool.Until, now+1)
	s.mu.Unlock()
	if current.pool.At < current.pool.Until {
		tail = append(tail, current)
	}
	if to == 0 || to > now {
		to = now
	}
	if from > to {
		return nil, nil
	}
	var result []strategyx.PoolSnapshot
	add := func(p strategyx.PoolSnapshot) error {
		if p.At > to || p.Until <= from {
			return nil
		}
		if len(result) > 0 {
			prev := &result[len(result)-1]
			if prev.Until > p.At {
				return fmt.Errorf("监控池历史时间重叠")
			}
			if prev.Until == p.At && samePool(*prev, p) {
				prev.Until = p.Until
				return nil
			}
		}
		if len(result) >= 100000 {
			return fmt.Errorf("监控池历史变更过多，请缩短时间范围")
		}
		p.Symbols = slices.Clone(p.Symbols)
		if p.Symbols == nil {
			p.Symbols = []string{}
		}
		p.Excluded = slices.Clone(p.Excluded)
		result = append(result, p)
		return nil
	}
	read := s.readFiles
	if s.db != nil {
		read = s.readSQLite
	}
	if err := read(universe, from, to, edgesOnly, add); err != nil {
		return nil, err
	}
	for _, item := range tail {
		if item.market == universe {
			if err := add(item.pool); err != nil {
				return nil, err
			}
		}
	}
	return result, nil
}

func (s *Store) readFiles(universe string, from, to int64, edgesOnly bool, add func(strategyx.PoolSnapshot) error) error {
	dir := filepath.Join(s.dir, universe)
	entries, err := os.ReadDir(dir)
	if err != nil {
		// Windows 有时也以路径不存在报告同名的普通文件。
		if _, statErr := os.Stat(dir); !os.IsNotExist(err) || !os.IsNotExist(statErr) {
			return err
		}
	}
	first, last := day(from), day(to)
	var paths []string
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ".jsonl")
		if !ok || name < first || name > last || !entry.Type().IsRegular() {
			continue
		}
		if _, err := time.Parse(time.DateOnly, name); err != nil {
			continue
		}
		paths = append(paths, filepath.Join(dir, entry.Name()))
	}
	if edgesOnly && len(paths) > 2 {
		paths = []string{paths[0], paths[len(paths)-1]}
	}
	budget := 64 << 20
	for _, path := range paths {
		if err := readDay(path, &budget, add); err != nil {
			return err
		}
	}
	return nil
}

func readDay(path string, budget *int, add func(strategyx.PoolSnapshot) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(nil, 1<<20)
	var prev strategyx.PoolSnapshot
	for scanner.Scan() {
		line := scanner.Bytes()
		if budget != nil {
			*budget -= len(line) + 1
			if *budget < 0 {
				return fmt.Errorf("监控池历史读取超过 64 MiB，请缩短回测区间")
			}
		}
		var rec record
		if json.Unmarshal(line, &rec) != nil || rec.Unknown || (!rec.Repeat && rec.Symbols == nil) || rec.At < prev.Until || rec.Until <= rec.At || day(rec.At)+".jsonl" != filepath.Base(path) || day(rec.At) != day(rec.Until-1) {
			return fmt.Errorf("监控池历史文件 %s 无效", filepath.Base(path))
		}
		if rec.Repeat {
			if prev.Until == 0 || rec.At != prev.Until || rec.Symbols != nil || len(rec.Excluded) != 0 {
				return fmt.Errorf("监控池历史文件 %s 的连续记录缺少前序成员", filepath.Base(path))
			}
			rec.Symbols, rec.Excluded = prev.Symbols, prev.Excluded
		}
		prev = strategyx.PoolSnapshot{At: rec.At, Until: rec.Until, Symbols: rec.Symbols, Excluded: rec.Excluded}
		if err := add(prev); err != nil {
			return err
		}
	}
	return scanner.Err()
}
