package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"binance-trader/internal/model"
)

func (s *SQLiteStore) snapshot(kind string) ([]byte, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	var raw []byte
	var got string
	err := s.db.QueryRow("SELECT kind,body FROM snapshots WHERE account_id=?", s.id).Scan(&got, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	if got != kind {
		return nil, errors.New("交易账本类型不匹配")
	}
	return raw, nil
}

func (s *SQLiteStore) LoadPortfolio() ([]byte, error) { return s.snapshot("portfolio") }
func (s *SQLiteStore) LoadState() (*model.RuntimeState, error) {
	raw, err := s.snapshot("runtime")
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeRuntime(raw)
}

func (s *SQLiteStore) HasClientOrder(id string) (bool, error) {
	if err := s.ready(); err != nil {
		return false, err
	}
	var seen bool
	err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM client_orders WHERE account_id=? AND client_id=?)", s.id, id).Scan(&seen)
	return seen, err
}

// Read only fields needed for the storage invariants. The owning execution
// engine validates its complete image before it can submit or resume orders.
type snapshotHeader struct {
	Mode, Account string
	Version       int
	Cash          *float64
}

func decodeHeader(raw []byte, kind string) (snapshotHeader, error) {
	var h snapshotHeader
	if err := json.Unmarshal(raw, &h); err != nil {
		return h, err
	}
	if h.Cash == nil {
		return h, errors.New("账本缺少现金余额")
	}
	if kind == "portfolio" && (h.Version != 1 || h.Account == "" || h.Mode != "paper" && h.Mode != "demo" && h.Mode != "live") {
		return h, errors.New("交易账本缺少有效的环境、账户或版本")
	}
	return h, nil
}

func saveSnapshot(tx *sql.Tx, id, kind string, raw []byte, client string) error {
	h, err := decodeHeader(raw, kind)
	if err != nil {
		return err
	}
	var previous float64
	var oldKind, oldMode, oldAccount string
	err = tx.QueryRow("SELECT kind,mode,identity,cash FROM snapshots WHERE account_id=?", id).Scan(&oldKind, &oldMode, &oldAccount, &previous)
	initial := errors.Is(err, sql.ErrNoRows)
	if !initial {
		if err != nil {
			return err
		}
		if oldKind != kind || oldMode != h.Mode || oldAccount != h.Account {
			return errors.New("禁止跨模式或跨账户覆盖账本")
		}
	}
	if kind == "portfolio" {
		// Only a new pending key must acquire a permanent reservation. Existing
		// orders may transition through any number of partial fills and retries.
		_, err = tx.Exec(`INSERT INTO client_orders(account_id,client_id)
			SELECT ?,k.key FROM json_each(?,'$.Pending') k
			EXCEPT SELECT account_id,client_id FROM order_intents WHERE account_id=?`, id, string(raw), id)
		if err != nil {
			return fmt.Errorf("委托编号已使用或无法预留: %w", err)
		}
		if initial {
			// Some historical journals were truncated, but the last 2,000
			// completed orders may still be present in the portfolio image.
			_, err = tx.Exec(`INSERT OR IGNORE INTO client_orders(account_id,client_id)
				SELECT ?,json_extract(value,'$.clientOrderId') FROM json_each(?,'$.Recent')
				WHERE length(json_extract(value,'$.clientOrderId'))>0`, id, string(raw))
			if err != nil {
				return err
			}
		}
	}
	now := time.Now().UnixMilli()
	if initial || *h.Cash != previous {
		var delta any
		if !initial {
			delta = *h.Cash - previous
		}
		_, err = tx.Exec("INSERT INTO ledger_entries(account_id,cash,delta,client_id,updated_at) VALUES(?,?,?,NULLIF(?,''),?)", id, *h.Cash, delta, client, now)
		if err != nil {
			return err
		}
	}
	_, err = tx.Exec(`INSERT INTO snapshots(account_id,kind,mode,identity,cash,body,updated_at) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(account_id) DO UPDATE SET cash=excluded.cash,body=excluded.body,updated_at=excluded.updated_at`,
		id, kind, h.Mode, h.Account, *h.Cash, string(raw), now)
	return err
}

func (s *SQLiteStore) SaveState(st model.RuntimeState) error { return s.save("runtime", st, nil, nil) }
func (s *SQLiteStore) SaveStateIf(st model.RuntimeState, check func(*sql.Tx, string) error) error {
	return s.saveIf("runtime", st, nil, nil, check)
}
func (s *SQLiteStore) SaveStateWithReport(st model.RuntimeState, order *model.Order, trade *model.TradeRecord) error {
	return s.save("runtime", st, order, trade)
}
func (s *SQLiteStore) SavePortfolio(state any, order *model.Order, trade *model.TradeRecord) error {
	return s.save("portfolio", state, order, trade)
}

func (s *SQLiteStore) save(kind string, state any, order *model.Order, trade *model.TradeRecord) error {
	return s.saveIf(kind, state, order, trade, nil)
}

// SavePortfolioIf checks admission in the transaction that reserves an order
// or books its simulated fill. The journal supplies the account identity.
func (s *SQLiteStore) SavePortfolioIf(state any, order *model.Order, check func(*sql.Tx, string) error) error {
	return s.saveIf("portfolio", state, order, nil, check)
}

// CheckPortfolio rechecks admission against this ledger without rewriting a
// snapshot or holding a transaction across any exchange request.
func (s *SQLiteStore) CheckPortfolio(check func(*sql.Tx, string) error) error {
	if err := s.ready(); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return check(tx, s.id)
}

func (s *SQLiteStore) saveIf(kind string, state any, order *model.Order, trade *model.TradeRecord, check func(*sql.Tx, string) error) error {
	if err := s.ready(); err != nil {
		return err
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	var orderNote, tradeNote []byte
	if order != nil {
		orderNote = s.annotation(*order)
	}
	if trade != nil {
		tradeNote = s.annotation(*trade)
	}
	retry := false
	err = s.commitReport(kind, raw, order, trade, check, orderNote, tradeNote, &retry)
	if retry {
		// The first transaction was rolled back. Recheck admission under
		// the writer lock, preserving every normal ledger constraint.
		return s.commitReport(kind, raw, order, trade, check, nil, nil, nil)
	}
	return err
}

func (s *SQLiteStore) commitReport(kind string, raw []byte, order *model.Order, trade *model.TradeRecord, check func(*sql.Tx, string) error, orderNote, tradeNote []byte, retry *bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if check != nil {
		if err = check(tx, s.id); err != nil {
			return err
		}
	}
	client := ""
	if order != nil {
		client = order.ClientID
	}
	if err = saveSnapshot(tx, s.id, kind, raw, client); err != nil {
		return err
	}
	if order != nil {
		if err = appendSQL(tx, s.id, "orders", order, orderNote); err != nil {
			if retry != nil && len(orderNote) > 0 {
				*retry = annotationTooLarge(err)
			}
			return err
		}
	}
	if trade != nil {
		if err = appendSQL(tx, s.id, "trades", trade, tradeNote); err != nil {
			if retry != nil && len(orderNote)+len(tradeNote) > 0 {
				*retry = annotationTooLarge(err)
			}
			return err
		}
	}
	return tx.Commit()
}

// HasExposure is used before displacing an execution environment. It checks
// durable state, not the legacy files left behind as migration evidence.
func (db *Database) HasExposure(id string) (bool, error) {
	s := db.Account(id)
	if id == "legacy" {
		st, err := s.LoadState()
		if err != nil {
			return false, err
		}
		return st != nil && (st.Halted || len(st.Locks)+len(st.Pending)+len(st.Positions) > 0), nil
	}
	raw, err := s.LoadPortfolio()
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	h, err := decodeHeader(raw, "portfolio")
	if err != nil {
		return false, err
	}
	if (id == "default-demo" || id == "default-paper" || id == "default-live") && id != "default-"+h.Mode {
		return false, errors.New("交易账本环境不匹配")
	}
	var v exposureView
	if err = json.Unmarshal(raw, &v); err != nil {
		return false, err
	}
	return v.hasExposure()
}

type exposureView struct {
	Open, Pending map[string]json.RawMessage
	Dust          map[string]struct{ Borrow bool }
	Quotes        map[string]struct{ Status string }
	Assets        map[string]float64
	P2P           *struct {
		Unknown string
		Orders  []struct{ Status string }
	}
}

func (v exposureView) hasExposure() (bool, error) {
	if v.Open == nil || v.Pending == nil {
		return false, errors.New("交易账本缺少持仓或未决委托")
	}
	if len(v.Open)+len(v.Pending) > 0 {
		return true, nil
	}
	for _, r := range v.Dust {
		if r.Borrow {
			return true, nil
		}
	}
	for _, qty := range v.Assets {
		if qty != 0 {
			return true, nil
		}
	}
	for _, q := range v.Quotes {
		switch q.Status {
		case "SUCCESS", "FAIL", "QUOTED":
		default:
			return true, nil
		}
	}
	if v.P2P != nil {
		if v.P2P.Unknown != "" {
			return true, nil
		}
		for _, order := range v.P2P.Orders {
			switch order.Status {
			case "EXPIRED", "CANCELED", "COMPLETED":
			default:
				return true, nil
			}
		}
	}
	return false, nil
}
