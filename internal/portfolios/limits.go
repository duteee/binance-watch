package portfolios

import (
	"database/sql"
	"encoding/json"
	"errors"
	"sync/atomic"

	"binance-trader/internal/config"
)

// Orders always inherit the account's environment and credential guards. Only
// risk thresholds and execution preferences may be overridden by the terminal.
type orderLimits struct {
	Risk           config.RiskConfig `json:"risk"`
	OrderType      string            `json:"orderType"`
	MaxSlippageBps int               `json:"maxSlippageBps"`
}

type AccountLimits struct {
	db      *sql.DB
	id      string
	current atomic.Pointer[orderLimits]
}

func (v orderLimits) apply(c config.Config) config.Config {
	c.Risk = v.Risk
	c.Execution.OrderType, c.Execution.MaxSlippageBps = v.OrderType, v.MaxSlippageBps
	return c
}

func loadLimits(db *sql.DB, id string) (*AccountLimits, error) {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS account_limits (
        account_id TEXT NOT NULL PRIMARY KEY REFERENCES profiles(id),
        body TEXT NOT NULL CHECK(json_valid(body) AND json_type(body)='object')
    )`); err != nil {
		return nil, err
	}
	limits := &AccountLimits{db: db, id: id}
	var raw []byte
	err := db.QueryRow("SELECT body FROM account_limits WHERE account_id=?", id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return limits, nil
	}
	if err != nil {
		return nil, err
	}
	var v orderLimits
	if json.Unmarshal(raw, &v) != nil || v.apply(config.Default()).Validate() != nil {
		return nil, errors.New("账户风控或委托参数损坏，请核查账本")
	}
	limits.current.Store(&v)
	return limits, nil
}

func (a *AccountLimits) Apply(base config.Config) config.Config {
	if a != nil {
		if v := a.current.Load(); v != nil {
			return v.apply(base)
		}
	}
	return base
}

// Config supplies the same limits to the UI and independent health monitors
// that the trading desk uses. No credentials or permissions come from SQLite.
func (s *Session) Config(base config.Config) config.Config {
	return s.Limits.Apply(scoped(base, s.Profile))
}

// Update is serialized by the API settings lock and this account's routing
// lock. Stage the local settings first. Failed shared file writes roll back
// SQLite, and no new risk policy becomes visible before commit.
func (a *AccountLimits) Update(risk config.RiskConfig, execution config.ExecutionConfig, saveShared func() error) error {
	v := orderLimits{Risk: risk, OrderType: execution.OrderType, MaxSlippageBps: execution.MaxSlippageBps}
	if err := v.apply(config.Default()).Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`INSERT INTO account_limits(account_id,body) VALUES(?,?)
        ON CONFLICT(account_id) DO UPDATE SET body=excluded.body`, a.id, string(raw)); err != nil {
		return err
	}
	if err = saveShared(); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	a.current.Store(&v)
	return nil
}
