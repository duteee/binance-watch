package notify

import (
	"container/list"
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

type Reliability struct {
	Buffered  int64  `json:"buffered"`
	Staged    int64  `json:"staged"`
	Recovered uint64 `json:"recovered"`
	Retries   uint64 `json:"retries"`
	Degraded  bool   `json:"degraded"`
	Overflow  uint64 `json:"overflow"`
}

func (c *Center) reliability(st *accountState) Reliability {
	return Reliability{
		Buffered: st.buffered.Load(), Staged: max(0, st.staged.Load()),
		Recovered: st.recovered.Load(), Retries: st.retries.Load(), Overflow: st.overflow.Load(),
		Degraded: c.Configured() && c.disk.Load() == nil || c.writeError.Load() || c.moveError.Load() || c.replayError.Load() || c.quarantined.Load(),
	}
}

const (
	fastCapacity = 2048
	// Preserve trading memory even if both independent writes keep failing.
	// Ledger events can still be recovered without the in-memory copy.
	memoryLimit = 65536
	batchSize   = 32
)

type intake struct {
	life                               sync.Mutex // only protects the memory queue. Never held across I/O.
	closed                             bool
	buffered                           map[bufferedFact]struct{}
	fast                               chan envelope
	overflow                           list.List
	wakeWriter, wakeMover, writerDone  chan struct{}
	disk                               atomic.Pointer[spool]
	writeError, moveError, replayError atomic.Bool
	quarantined                        atomic.Bool
}

func wake(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (c *Center) startIntake(ctx context.Context) {
	c.buffered = make(map[bufferedFact]struct{})
	c.fast = make(chan envelope, fastCapacity)
	c.wakeWriter = make(chan struct{}, 1)
	c.wakeMover = make(chan struct{}, 1)
	c.writerDone = make(chan struct{})
	start := c.attachSpool()
	c.done.Go(func() { c.stage(ctx) })
	c.done.Go(func() { c.forward(start) })
	c.done.Go(func() { c.maintain(ctx) })
}

// Only the mover reopens a failed spool. No writer can insert until the
// previous process's high-water mark is known.
func (c *Center) attachSpool() int64 {
	s, err := openSpool(c.db)
	if err != nil {
		return 0
	}
	var high int64
	bad, err := s.hasQuarantine()
	if err != nil || s.db.QueryRow("SELECT coalesce(max(seq),0) FROM pending WHERE quarantined=0").Scan(&high) != nil {
		_ = s.close()
		return 0
	}
	c.quarantined.Store(bad)
	c.disk.Store(s)
	return high
}

func (c *Center) push(st *accountState, env envelope) {
	key := env.identity()
	c.life.Lock()
	defer c.life.Unlock()
	if c.closed {
		return
	}
	if _, seen := c.buffered[key]; seen {
		return
	}
	if len(c.buffered) >= memoryLimit {
		st.dropped.Add(1)
		return
	}
	c.buffered[key] = struct{}{}
	st.buffered.Add(1)
	// New arrivals cannot jump the line when the fast queue starts draining.
	if c.overflow.Len() == 0 && len(c.fast) < cap(c.fast) {
		c.fast <- env
	} else {
		c.overflow.PushBack(env)
		st.overflow.Add(1)
	}
	wake(c.wakeWriter)
}

func (c *Center) take() ([]envelope, bool) {
	c.life.Lock()
	defer c.life.Unlock()
	n := min(batchSize, len(c.fast)+c.overflow.Len())
	var batch []envelope
	if n > 0 {
		batch = make([]envelope, 0, n)
	}
	for len(batch) < n {
		if len(c.fast) > 0 {
			batch = append(batch, <-c.fast)
		} else {
			batch = append(batch, c.overflow.Remove(c.overflow.Front()).(envelope))
		}
	}
	return batch, c.closed
}

func (c *Center) release(batch []envelope) {
	c.life.Lock()
	defer c.life.Unlock()
	for _, env := range batch {
		delete(c.buffered, env.identity())
		c.state(env.account).buffered.Add(-1)
	}
}

func (c *Center) retried(batch []envelope) {
	for _, env := range batch {
		c.state(env.account).retries.Add(1)
	}
}

func (c *Center) stage(ctx context.Context) {
	defer close(c.writerDone)
	var shutdownDeadline time.Time
	for {
		batch, closed := c.take()
		if len(batch) == 0 {
			if closed {
				return
			}
			select {
			case <-ctx.Done():
			case <-c.wakeWriter:
			}
			continue
		}
		payloads := make([][]byte, 0, len(batch))
		for _, env := range batch {
			data, err := json.Marshal(c.freeze(env))
			if err != nil {
				payloads = nil
				break
			}
			payloads = append(payloads, data)
		}
		delay := 25 * time.Millisecond
		for {
			s := c.disk.Load()
			if s != nil && len(payloads) != 0 && s.putBatch(payloads) == nil {
				for _, env := range batch {
					c.state(env.account).staged.Add(1)
				}
				c.writeError.Store(false)
				wake(c.wakeMover)
				break
			}
			if !c.writeError.Swap(true) {
				slog.Warn("通知暂存不可用，后台尝试直接写入发件箱")
			}
			c.retried(batch)
			// No healthy spool (read-only directory, SQLITE_FULL, etc.).
			// Do not discard the batch or let a second failure affect trading.
			if c.enqueueBatch(batch, false) == nil {
				break
			}
			if ctx.Err() != nil {
				// A short lock during graceful shutdown can still clear. If
				// both stores stay unavailable, never wait once per batch.
				if shutdownDeadline.IsZero() {
					shutdownDeadline = time.Now().Add(2 * time.Second)
				}
				if time.Now().After(shutdownDeadline) {
					slog.Error("关闭时通知暂存及发件箱均不可写，未持久化通知可能丢失")
					for len(batch) > 0 {
						for _, env := range batch {
							c.state(env.account).dropped.Add(1)
						}
						c.release(batch)
						batch, _ = c.take()
					}
					return
				}
				time.Sleep(min(delay, 200*time.Millisecond))
				continue
			}
			select {
			case <-time.After(delay):
			case <-ctx.Done():
			}
			delay = min(time.Second, 2*delay)
		}
		c.release(batch)
	}
}

// Recount only pre-existing rows, on the mover rather than the startup or
// trading path. Later inserts are counted by the staging worker.
func (c *Center) countPending(s *spool, high int64) error {
	var after int64
	counts := map[string]int64{}
	for after < high {
		rows, err := s.peekAfter(after, 128)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		for _, row := range rows {
			after = row.seq
			if after > high {
				break
			}
			var f struct{ Account string }
			if json.Unmarshal(row.payload, &f) == nil {
				counts[f.Account]++
			}
		}
	}
	for account, n := range counts {
		c.state(account).staged.Add(n)
	}
	return nil
}

func (c *Center) forward(high int64) {
	delay := 25 * time.Millisecond
	stopping := false
	for {
		s := c.disk.Load()
		if s == nil {
			high = c.attachSpool()
			s = c.disk.Load()
		}
		var more, failed bool
		switch {
		case s == nil:
			failed = true
		case high > 0:
			if c.countPending(s, high) == nil {
				high = 0
				continue
			}
			failed = true
		default:
			var err error
			more, err = c.move(s)
			failed = err != nil
		}
		if failed {
			if !c.moveError.Swap(true) {
				slog.Warn("通知暂存转入失败，保留记录并重试")
			}
		} else {
			c.moveError.Store(false)
			delay = 25 * time.Millisecond
			if more {
				continue
			}
		}
		if stopping {
			return
		}
		if failed {
			// Ordinary wakeups must not bypass database backoff.
			select {
			case <-c.writerDone:
				stopping = true
			case <-time.After(delay):
			}
			delay = min(time.Second, 2*delay)
		} else {
			select {
			case <-c.writerDone:
				stopping = true
			case <-c.wakeMover:
			}
		}
	}
}

func (c *Center) move(s *spool) (bool, error) {
	rows, err := s.peekBatch(batchSize)
	if err != nil || len(rows) == 0 {
		return false, err
	}
	var batch []envelope
	var seqs, invalid []int64
	var accounts []*accountState
	for _, row := range rows {
		var f durableEvent
		if json.Unmarshal(row.payload, &f) != nil || f.Account == "" || f.Created <= 0 || f.Event.Key == "" || titles[f.Event.Kind] == "" {
			invalid = append(invalid, row.seq)
			continue
		}
		if env, ok := c.restore(f); ok {
			batch = append(batch, env)
		}
		accounts = append(accounts, c.state(f.Account))
		seqs = append(seqs, row.seq)
	}
	if len(invalid) > 0 {
		if err := s.quarantine(invalid); err != nil {
			return false, err
		}
		if !c.quarantined.Swap(true) {
			slog.Error("通知暂存中存在无法识别的记录，已隔离保留")
		}
	}
	if err = c.enqueueBatch(batch, false); err == nil {
		err = s.ackBatch(seqs)
	}
	if err != nil {
		for _, st := range accounts {
			st.retries.Add(1)
		}
		return false, err
	}
	for _, st := range accounts {
		st.staged.Add(-1)
	}
	return true, nil
}
