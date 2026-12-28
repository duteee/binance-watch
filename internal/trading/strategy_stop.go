package trading

import (
	"context"
	"errors"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

var errEntryPaused = errors.New("账户已暂停开仓，取消策略委托")

func (d *Desk) entryPausedLocked() bool {
	_, manual := d.s.Locks["manual"]
	_, emergency := d.s.Locks["emergency"]
	return manual || emergency
}

// A read error blocks a new submission but is not proof of revocation for
// an existing exchange order. Its original ID must remain under observation.
func (d *Desk) entryStopped(o intent) (bool, error) {
	if err := d.entryPermission(o.Ticket, true); err != nil {
		return true, err
	}
	var err error
	if d.portfolioStore != nil {
		err = d.portfolioStore.CheckPortfolio(o.checkStrategy)
	}
	d.mu.Lock()
	paused := d.entryPausedLocked()
	d.mu.Unlock()
	if paused {
		return true, errEntryPaused
	}
	if err != nil && !errors.Is(err, strategyx.ErrInactiveStrategy) {
		return false, errors.New("策略开关核对失败，禁止发送新委托")
	}
	return err != nil, err
}

// RecheckStrategyEntries is a coalesced wakeup, never the source of truth.
// Normal polling also checks persisted switches after a restart or a busy ID.
func (d *Desk) RecheckStrategyEntries() {
	select {
	case d.recheckEntries <- struct{}{}:
	default:
	}
}

func (d *Desk) recheckPending(ctx context.Context) {
	d.mu.Lock()
	var ids []string
	for id, o := range d.s.Pending {
		if o.strategyEntry() {
			ids = append(ids, id)
		}
	}
	d.mu.Unlock()
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		d.routeMu.RLock()
		if o, ok := d.claim(id); ok {
			if stopped, err := d.entryStopped(o); stopped {
				_, _ = d.cancelEntry(ctx, o, err)
			}
			d.release(id)
		}
		d.routeMu.RUnlock()
	}
}

// The caller still owns the ID. Only locally held or definitely unsent
// orders may be canceled without an authenticated exchange report.
func (d *Desk) cancelUnsent(o intent, reason error) (*model.Order, error) {
	order, err := d.apply(o, "CANCELED", o.Order.FilledQty, o.Order.FilledPx, reason.Error())
	if err != nil {
		return order, err
	}
	return order, reason
}

func (d *Desk) cancelEntry(ctx context.Context, o intent, reason error) (*model.Order, error) {
	if d.x.mode == Paper || o.Order.Status == "WAITING" {
		return d.cancelUnsent(o, reason)
	}
	if !o.Acknowledged || !cancelable(o.Order.Status) {
		// A crash or timeout can leave a POST with an unknown outcome.
		// Query first and use the freshly booked cumulative quantity.
		return d.entryReport(ctx, o, "GET")
	}
	return d.withdrawEntry(ctx, o)
}

func (d *Desk) withdrawEntry(ctx context.Context, o intent) (*model.Order, error) {
	// A failed cancellation can return a perfectly valid GET showing an
	// open remainder. Only a terminal report clears this order's lock.
	d.problem(o.Order.ClientID, errors.New("策略开仓撤单尚未确认，等待交易所核对"))
	return d.remote(ctx, o, "DELETE")
}

func cancelable(status string) bool {
	return status == "NEW" || status == "PARTIALLY_FILLED"
}

// A stop can race a POST or GET. Recheck before releasing the ID and
// withdraw only the remainder. A failed DELETE uses remote's normal GET
// fallback, never a second POST or an unbounded cancel loop.
func (d *Desk) entryReport(ctx context.Context, o intent, method string) (*model.Order, error) {
	order, err := d.remote(ctx, o, method)
	if err != nil || order == nil || !o.strategyEntry() || !cancelable(order.Status) {
		return order, err
	}
	d.mu.Lock()
	current, pending := d.s.Pending[o.Order.ClientID]
	d.mu.Unlock()
	if pending && current.Acknowledged {
		if stopped, _ := d.entryStopped(current); stopped {
			return d.withdrawEntry(ctx, current)
		}
	}
	return order, nil
}
