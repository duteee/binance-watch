package store

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"binance-trader/internal/model"
)

// Store 为每个交易账户提供独立流水。主服务用 SQLite，文件实现保留给离线演练与旧格式兼容。
type Store interface {
	AppendOrder(o model.Order) error
	AppendSignal(s model.Signal) error
	AppendEvent(kind, msg string) error
	LoadRecentOrders(limit int) []model.Order
	LoadRecentSignals(limit int) []model.Signal
	Close() error
}

// StateStore 提供单市场重启恢复所需的持仓、盈亏和熔断状态。
type StateStore interface {
	LoadState() (*model.RuntimeState, error)
	SaveState(st model.RuntimeState) error
}

// AuditStore 提供已平仓台账和决策审计。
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
		f, err := openLog(filepath.Join(dir, name+".jsonl"))
		if err != nil {
			_ = fs.Close()
			return nil, err
		}
		fs.files[name] = f
	}
	if err := fs.loadInitial(); err != nil {
		_ = fs.Close()
		return nil, err
	}
	return fs, nil
}

// A crash can leave a partial last line. Keep it for inspection and ensure
// the next successful append is independently readable on the next restart.
func openLog(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && info.Size() > 0 {
		var tail [1]byte
		if _, err = f.ReadAt(tail[:], info.Size()-1); err == nil && tail[0] != '\n' {
			_, err = f.Write([]byte{'\n'})
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func (fs *FileStore) loadInitial() error {
	if err := loadRecent(fs.files["orders"], &fs.orders); err != nil {
		return err
	}
	if err := loadRecent(fs.files["signals"], &fs.signals); err != nil {
		return err
	}
	if err := loadRecent(fs.files["trades"], &fs.trades); err != nil {
		return err
	}
	return loadRecent(fs.files["audit"], &fs.audits)
}

const maxLogLine = 16 * 1024 * 1024

func loadRecent[T any](f *os.File, rows *[]T) error {
	// openLog may have appended a newline after an interrupted write.
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), maxLogLine)
	skipped := 0
	for sc.Scan() {
		var row T
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			skipped++
			continue
		}
		*rows = trimAppend(*rows, row)
	}
	if skipped > 0 {
		slog.Warn("skipped malformed JSONL records", "file", f.Name(), "rows", skipped)
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("replay %s: %w", f.Name(), err)
	}
	return nil
}

func (fs *FileStore) appendLocked(kind string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b)+1 > maxLogLine {
		return fmt.Errorf("record exceeds %d byte replay limit", maxLogLine)
	}
	f := fs.files[kind]
	if f == nil {
		return fmt.Errorf("%s: %w", kind, os.ErrClosed)
	}
	_, err = f.Write(append(b, '\n'))
	return err
}

const maxRecent = 2000

func trimAppend[T any](s []T, v T) []T {
	s = append(s, v)
	if len(s) > maxRecent {
		s = s[len(s)-maxRecent:]
	}
	return s
}

func appendRecent[T any](fs *FileStore, kind string, rows *[]T, v T) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if err := fs.appendLocked(kind, v); err != nil {
		return fmt.Errorf("append %s: %w", kind, err)
	}
	*rows = trimAppend(*rows, v)
	return nil
}

func (fs *FileStore) AppendOrder(o model.Order) error {
	o.JournalActivities = nil
	return appendRecent(fs, "orders", &fs.orders, o)
}

func (fs *FileStore) AppendSignal(s model.Signal) error {
	s.Publication = nil
	s.JournalMode = ""
	return appendRecent(fs, "signals", &fs.signals, s)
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
	return reversedSlice(fs.orders, limit)
}

func (fs *FileStore) LoadRecentSignals(limit int) []model.Signal {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return reversedSlice(fs.signals, limit)
}

func (fs *FileStore) AppendTrade(tr model.TradeRecord) error {
	tr.Publication = nil
	return appendRecent(fs, "trades", &fs.trades, tr)
}

func (fs *FileStore) AppendAudit(ev model.AuditEvent) error {
	ev.Publication = nil
	ev.JournalMode = ""
	ev.JournalActivities = nil
	return appendRecent(fs, "audit", &fs.audits, ev)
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
	var err error
	for name, f := range fs.files {
		err = errors.Join(err, f.Close())
		delete(fs.files, name)
	}
	return err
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
	return decodeRuntime(b)
}

// Validate before converting slices to maps. Duplicate or invalid positions
// would otherwise disappear on the very next state write.
func decodeRuntime(b []byte) (*model.RuntimeState, error) {
	var st model.RuntimeState
	if _, err := decodeHeader(b, "runtime"); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, err
	}
	seen := make(map[string]*model.Position, len(st.Positions))
	for symbol, dust := range st.SpotDust {
		if symbol == "" || dust.Cost <= 0 || dust.Qty <= 0 {
			return nil, fmt.Errorf("单市场账本零散余额异常")
		}
	}
	for i := range st.Positions {
		p := &st.Positions[i]
		if p.Symbol == "" || p.Qty <= 0 || seen[p.Symbol] != nil || p.EntryPrice <= 0 || p.Side != "LONG" && p.Side != "SHORT" {
			return nil, fmt.Errorf("单市场账本持仓缺失、重复或无效")
		}
		seen[p.Symbol] = p
	}
	for key, in := range st.Pending {
		p := seen[key]
		opening := in.Kind == "OPEN" && p == nil
		closing := (in.Kind == "CLOSE" || in.Kind == "SCALE") && p != nil
		if in.Signal.IsAdd() {
			closing = false
			opening = in.Kind == "OPEN" && in.Signal.MatchesScaleIn(p, false) &&
				in.ClientID != p.EntryClientID && in.Universe == p.Universe &&
				(in.Side == "BUY" && p.Side == "LONG" || in.Side == "SELL" && p.Side == "SHORT")
		}
		if key == "" || in.Symbol != key || in.ClientID == "" || in.Qty <= 0 || !opening && !closing {
			return nil, fmt.Errorf("单市场账本未决委托与持仓不符")
		}
	}
	return &st, nil
}

func (fs *FileStore) SaveState(st model.RuntimeState) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return SaveJSON(fs.statePath(), st)
}

// SaveJSON synchronizes the new snapshot before replacing the old one.
// The owner of the file must serialize writes.
func SaveJSON(path string, st any) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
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
	return os.Rename(tmp, path)
}
