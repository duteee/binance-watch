package portfolios

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"binance-trader/internal/profiles"
	"binance-trader/internal/trading"
)

var errClosed = errors.New("账户服务已关闭")

// One immutable snapshot publishes the selected session and every desk that
// feeds must track. Never wait for m.mu in callbacks: a drain may be waiting
// for those same callbacks to finish.
type sessionSet struct {
	active  *Session
	byID    map[string]*Session
	ordered []*Session
}

func (m *Manager) publish(active *Session, sessions map[string]*Session) {
	ordered := slices.SortedFunc(maps.Values(sessions), func(a, b *Session) int { return strings.Compare(a.ID, b.ID) })
	m.current.Store(&sessionSet{active: active, byID: sessions, ordered: ordered})
}

func (m *Manager) replace(next *Session) {
	before := m.current.Load()
	all := maps.Clone(before.byID)
	all[next.ID] = next
	active := before.active
	if next.ID == active.ID {
		active = next
	}
	m.publish(active, all)
}

func (m *Manager) Active() *Session { return m.current.Load().active }

// Running returns sessions in stable account-ID order. Session metadata is
// immutable; Desk identity survives selection, background and name changes.
func (m *Manager) Running() []*Session { return slices.Clone(m.current.Load().ordered) }

// SetEmitter applies to already-open desks as well as future ones. An event
// always belongs to its source account, even during handover or shutdown.
func (m *Manager) SetEmitter(send func(id, kind string, value any)) {
	if send == nil {
		m.emitter.Store(nil)
		return
	}
	m.emitter.Store(&send)
}

// restore constructs every authorized desk before any worker starts. A failed
// background account keeps its preference, so the operator can fix it or
// explicitly remove it after reconciliation. A live exposure cannot be skipped.
func (m *Manager) restore(p profiles.Profile) error {
	all, err := m.reg.List()
	if err != nil {
		return err
	}
	// Check before creating a new journal or assigning imported strategy
	// enablement. A failed migration must not claim another account's history.
	required, err := liveExposures(m.db, "")
	if err != nil {
		return err
	}
	for id := range required {
		owner, err := m.reg.Get(id)
		if err != nil || owner.Mode != trading.Live || id != p.ID && !owner.Background {
			return errUnmanaged
		}
		if _, _, err := m.credentials(owner); err != nil {
			return fmt.Errorf("无法接管实盘账户 %s，请核对原有凭据及实盘权限，%w", id, err)
		}
	}
	running := make(map[string]*Session)
	active, activeErr := m.openSession(p)
	if activeErr == nil {
		running[p.ID] = active
	} else if required[p.ID] || len(required) == 0 {
		return activeErr
	}

	for _, bg := range all {
		if !bg.Background || bg.ID == p.ID {
			continue
		}
		session, err := m.openSession(bg)
		if err != nil {
			if required[bg.ID] {
				return fmt.Errorf("实盘账户 %s 未能恢复，%w", bg.ID, err)
			}
			slog.Warn("后台账户未恢复，请核对凭据、权限及原账本", "account", bg.ID, "mode", bg.Mode, "err", err)
			continue
		}
		running[bg.ID] = session
	}
	if activeErr != nil {
		// Never select a live account implicitly because a different account
		// failed. Recover explicitly requested supervision behind local paper.
		active = running["default-paper"]
		if active == nil {
			paper, err := m.reg.Get("default-paper")
			if err != nil {
				return err
			}
			active, err = m.openSession(paper)
			if err != nil {
				return err
			}
			running[active.ID] = active
		}
		slog.Warn("原选中账户无法恢复，已切至默认本地模拟以继续后台实盘监控", "account", p.ID, "err", activeErr)
	}
	m.publish(active, running)
	return nil
}

func (m *Manager) Start(start Start) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.start != nil || start == nil {
		return
	}
	m.start = start
	for _, s := range m.Running() {
		m.launch(s)
	}
}

func (m *Manager) launch(s *Session) {
	if _, started := m.drains[s.ID]; started || m.start == nil {
		return
	}
	m.drains[s.ID] = m.start(s)
}

func (m *Manager) stop(s *Session) {
	if drain := m.drains[s.ID]; drain != nil {
		drain()
	}
	delete(m.drains, s.ID)
}

func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	for _, s := range m.Running() {
		m.stop(s)
	}
	m.publish(m.Active(), nil)
}

func (m *Manager) target(ctx context.Context, id, revision string) (profiles.Profile, error) {
	if m.closed || ctx.Err() != nil || revision != m.Active().Revision {
		return profiles.Profile{}, errors.New("账户已变化或服务正在关闭，请刷新")
	}
	p, err := m.reg.Get(id)
	if err != nil {
		return p, err
	}
	if p.Archived {
		return p, errors.New("账户已归档")
	}
	return p, nil
}

func (m *Manager) ready(s *Session) error {
	if err := s.Desk.SwitchReady(); err != nil {
		return err
	}
	return m.checkFlat(s.ID)
}

// Recheck after draining: a strategy might have submitted an order just
// before the stop signal. On any failure resume the same desk and ledger.
func (m *Manager) commit(ctx context.Context, leaving *Session, save func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var err error
	if leaving != nil {
		m.stop(leaving)
		err = m.ready(leaving)
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = save()
	}
	if err != nil && leaving != nil {
		m.launch(leaving)
	}
	return err
}

func (m *Manager) Activate(ctx context.Context, id, revision, confirmation string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, err := m.target(ctx, id, revision)
	if err != nil {
		return err
	}
	if confirmation != "activate-"+p.Mode {
		return errors.New("缺少目标交易环境确认")
	}
	before := m.current.Load()
	if id == before.active.ID {
		return nil
	}
	var leaving *Session
	if !before.active.Background {
		leaving = before.active
		if err := m.ready(leaving); err != nil {
			return err
		}
	}

	next := before.byID[id]
	if next == nil {
		next, err = m.openSession(p)
		if err != nil {
			return err
		}
	} else {
		if _, _, err := m.credentials(p); err != nil {
			return err
		}
		selected := *next
		selected.Revision = newRevision()
		next = &selected
	}
	if m.Prepare != nil && m.Prepare(id) != nil {
		return errors.New("账户服务初始化失败，已保留当前账户")
	}
	if err := m.commit(ctx, leaving, func() error { return m.reg.Select(id) }); err != nil {
		return err
	}
	all := maps.Clone(before.byID)
	if leaving != nil {
		delete(all, leaving.ID)
	}
	all[id] = next
	m.publish(next, all)
	m.launch(next)
	return nil
}

func (m *Manager) SetBackground(ctx context.Context, id, revision, confirm string, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, err := m.target(ctx, id, revision)
	if err != nil {
		return err
	}
	action := "background-off-"
	if enabled {
		action = "background-on-"
	}
	if confirm != action+p.Mode {
		return errors.New("请明确确认目标账户、环境和后台运行状态")
	}

	before := m.current.Load()
	session := before.byID[id]
	if enabled {
		if session == nil {
			session, err = m.openSession(p)
			if err != nil {
				return err
			}
		} else {
			if _, _, err := m.credentials(p); err != nil {
				return err
			}
			if p.Background {
				return nil
			}
		}
	} else if !p.Background {
		return nil
	}

	var leaving *Session
	if !enabled && id != before.active.ID {
		if session == nil {
			// A failed, flat background account can be removed without its
			// missing credentials. Exposure still forbids removing supervision.
			if err := m.checkFlat(id); err != nil {
				return err
			}
		} else {
			leaving = session
			if err := m.ready(leaving); err != nil {
				return err
			}
		}
	}
	if err := m.commit(ctx, leaving, func() error { return m.reg.SetBackground(id, enabled) }); err != nil {
		return err
	}
	if leaving != nil {
		all := maps.Clone(before.byID)
		delete(all, id)
		m.publish(before.active, all)
	} else if session != nil {
		updated := *session
		updated.Background = enabled
		m.replace(&updated)
		m.launch(&updated)
	}
	return nil
}
