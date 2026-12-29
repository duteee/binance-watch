// Package modelsignal accepts scoped numeric observations for immediate
// strategy evaluation. It has no broker, account credentials or order API.
package modelsignal

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"sync"
	"time"
)

const TokenPrefix = "btm_"

var (
	ErrDenied    = errors.New("模型令牌无效、已撤销或已过期")
	ErrConflict  = errors.New("已有相同授权或本账户已达 64 个授权上限")
	ErrSlow      = errors.New("模型请求过于频繁或上次信号仍在处理")
	ErrReplay    = errors.New("模型时间戳重复、乱序或超出最近 30 秒")
	ErrValues    = errors.New("请提交 1 至 32 个有效数值特征")
	ErrDispatch  = errors.New("策略未受理模型信号，请核对运行状态")
	ErrUncertain = errors.New("模型信号受理结果未知，请先核对账户事件与委托，勿重复上报")
	name         = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,31}$`)
)

func ValidName(v string) bool { return name.MatchString(v) }

type Scope struct {
	AccountID  string `json:"-"`
	StrategyID string `json:"strategyId"`
	Version    int    `json:"version"`
	Model      string `json:"model"`
	Universe   string `json:"universe"`
	Symbol     string `json:"symbol"`
}

type Grant struct {
	Scope
	ID        string             `json:"id"`
	CreatedAt int64              `json:"createdAt"`
	ExpiresAt int64              `json:"expiresAt"`
	LastAt    int64              `json:"lastAt,omitempty"`
	Values    map[string]float64 `json:"values,omitempty"`
}

type Signal struct {
	ExitEntryID                                        string // Nonempty restricts this observation to the named frozen position.
	AccountID, StrategyID, Model, Universe, Symbol, ID string
	Version                                            int
	TimeMS, SwitchRevision                             int64
	Values                                             map[string]float64
}

type credential struct {
	grant    Grant
	second   int64
	requests int
	busy     bool
}

type Store struct {
	db       *sql.DB
	now      func() time.Time
	mu       sync.Mutex
	tokens   map[[32]byte]*credential
	dispatch func(Signal) error
}

const schema = `
CREATE TABLE IF NOT EXISTS model_grants(
 id TEXT PRIMARY KEY, digest BLOB NOT NULL UNIQUE,
 account TEXT NOT NULL, strategy TEXT NOT NULL, version INTEGER NOT NULL,
 model TEXT NOT NULL, universe TEXT NOT NULL, symbol TEXT NOT NULL,
 created INTEGER NOT NULL, expires INTEGER NOT NULL, revoked INTEGER,
 last_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS model_active ON model_grants(account,expires) WHERE revoked IS NULL;
CREATE TABLE IF NOT EXISTS model_reports(
 id TEXT PRIMARY KEY, grant_id TEXT NOT NULL REFERENCES model_grants(id),
 source_at INTEGER NOT NULL, received_ms INTEGER NOT NULL, features TEXT NOT NULL,
 state TEXT NOT NULL, UNIQUE(grant_id,source_at)
);`

const columns = `g.id,g.account,g.strategy,g.version,g.model,g.universe,g.symbol,g.created,g.expires,g.last_at`

func scanGrant(rows *sql.Rows, g *Grant, extra any) error {
	return rows.Scan(&g.ID, &g.AccountID, &g.StrategyID, &g.Version, &g.Model, &g.Universe, &g.Symbol, &g.CreatedAt, &g.ExpiresAt, &g.LastAt, extra)
}

func New(db *sql.DB) (*Store, error) {
	if _, err := db.Exec(schema); err != nil {
		return nil, err
	}
	s := &Store{db: db, now: time.Now, tokens: make(map[[32]byte]*credential)}
	rows, err := db.Query(`SELECT `+columns+`,digest FROM model_grants g WHERE revoked IS NULL AND expires>?`, s.now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var g Grant
		var digest []byte
		if err := scanGrant(rows, &g, &digest); err != nil {
			return nil, err
		}
		if len(digest) != sha256.Size {
			return nil, errors.New("模型授权记录异常")
		}
		s.tokens[[32]byte(digest)] = &credential{grant: g}
	}
	return s, rows.Err()
}

func (s *Store) OnSignal(fn func(Signal) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dispatch = fn
}

func (s *Store) Issue(scope Scope) (Grant, string, error) {
	if !ValidName(scope.Model) || scope.AccountID == "" || scope.StrategyID == "" || scope.Symbol == "" || scope.Universe == "" || scope.Version < 0 {
		return Grant{}, "", ErrDenied
	}
	now := s.now().Unix()
	g := Grant{Scope: scope, ID: rand.Text(), CreatedAt: now, ExpiresAt: now + 30*86400}
	token := TokenPrefix + rand.Text() + rand.Text()
	digest := sha256.Sum256([]byte(token))
	s.mu.Lock()
	defer s.mu.Unlock()
	result, err := s.db.Exec(`INSERT INTO model_grants(id,digest,account,strategy,version,model,universe,symbol,created,expires)
 SELECT ?,?,?,?,?,?,?,?,?,?
 WHERE (SELECT count(*) FROM model_grants WHERE account=? AND revoked IS NULL AND expires>?)<64
 AND NOT EXISTS(SELECT 1 FROM model_grants WHERE account=? AND strategy=? AND version=? AND model=? AND universe=? AND symbol=? AND revoked IS NULL AND expires>?)`,
		g.ID, digest[:], g.AccountID, g.StrategyID, g.Version, g.Model, g.Universe, g.Symbol, g.CreatedAt, g.ExpiresAt,
		g.AccountID, now, g.AccountID, g.StrategyID, g.Version, g.Model, g.Universe, g.Symbol, now)
	if err != nil {
		return Grant{}, "", err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return Grant{}, "", ErrConflict
	}
	for k, c := range s.tokens {
		if c.grant.ExpiresAt <= now {
			delete(s.tokens, k)
		}
	}
	s.tokens[digest] = &credential{grant: g}
	return g, token, nil
}

func (s *Store) List(account string) ([]Grant, error) {
	rows, err := s.db.Query(`SELECT `+columns+`,r.features FROM model_grants g
 LEFT JOIN model_reports r ON r.grant_id=g.id AND r.source_at=g.last_at
 WHERE g.account=? AND g.revoked IS NULL AND g.expires>? ORDER BY g.created DESC,g.id`, account, s.now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Grant{}
	for rows.Next() {
		var g Grant
		var data []byte
		if err := scanGrant(rows, &g, &data); err != nil {
			return nil, err
		}
		if len(data) > 0 {
			if err := json.Unmarshal(data, &g.Values); err != nil {
				return nil, err
			}
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) Revoke(account, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	result, err := s.db.Exec(`UPDATE model_grants SET revoked=? WHERE id=? AND account=? AND revoked IS NULL`, s.now().Unix(), id, account)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return ErrDenied
	}
	for k, c := range s.tokens {
		if c.grant.ID == id {
			delete(s.tokens, k)
		}
	}
	return nil
}

// Authorize limits both endpoints before any strategy lookup or market read.
// Unknown tokens never allocate state or perform database work.
func (s *Store) Authorize(token string) (Grant, error) {
	digest := sha256.Sum256([]byte(token))
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().Unix()
	c := s.tokens[digest]
	if c == nil || now >= c.grant.ExpiresAt || now < c.grant.CreatedAt {
		return Grant{}, ErrDenied
	}
	if c.second != now {
		c.second = now
		c.requests = 0
	}
	if c.requests >= 4 {
		return Grant{}, ErrSlow
	}
	c.requests++
	return c.grant, nil
}

// Submit only uses the server-held scope. Reserve the timestamp durably before
// dispatch. A crash or failed callback must never replay a possibly used event.
func (s *Store) Submit(token string, revision, timestamp int64, values map[string]float64) (string, error) {
	return s.SubmitScoped(token, revision, timestamp, values, "")
}

func (s *Store) SubmitScoped(token string, revision, timestamp int64, values map[string]float64, exitEntryID string) (string, error) {
	if !ValidValues(values) {
		return "", ErrValues
	}
	digest := sha256.Sum256([]byte(token))
	s.mu.Lock()
	c, dispatch, now := s.tokens[digest], s.dispatch, s.now()
	switch {
	case c == nil || now.Unix() >= c.grant.ExpiresAt:
		s.mu.Unlock()
		return "", ErrDenied
	case timestamp < c.grant.CreatedAt || timestamp > now.Unix() || timestamp < now.Unix()-30:
		s.mu.Unlock()
		return "", ErrReplay
	case dispatch == nil:
		s.mu.Unlock()
		return "", ErrDispatch
	case c.busy:
		s.mu.Unlock()
		return "", ErrSlow
	}
	c.busy = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); c.busy = false; s.mu.Unlock() }()
	g := c.grant
	sig := Signal{AccountID: g.AccountID, StrategyID: g.StrategyID, Version: g.Version, SwitchRevision: revision, Model: g.Model, ExitEntryID: exitEntryID,
		Universe: g.Universe, Symbol: g.Symbol, ID: rand.Text(), TimeMS: now.UnixMilli(), Values: values}
	if err := s.reserve(g.ID, timestamp, sig); err != nil {
		return "", err
	}
	state := "delivered"
	err := dispatch(sig)
	if errors.Is(err, ErrUncertain) {
		state = "unknown"
	} else if err != nil {
		state = "rejected"
	}
	if _, dbErr := s.db.Exec("UPDATE model_reports SET state=? WHERE id=?", state, sig.ID); dbErr != nil || state == "unknown" {
		return "", ErrUncertain
	}
	if err != nil {
		return "", ErrDispatch
	}
	return sig.ID, nil
}

func (s *Store) reserve(id string, timestamp int64, sig Signal) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := s.now().Unix()
	if timestamp < now-30 || timestamp > now {
		return ErrReplay
	}
	result, err := tx.Exec(`UPDATE model_grants SET last_at=? WHERE id=? AND revoked IS NULL AND expires>? AND last_at<?`, timestamp, id, now, timestamp)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return ErrReplay
	}
	data, err := json.Marshal(sig.Values)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO model_reports(id,grant_id,source_at,received_ms,features,state) VALUES(?,?,?,?,?,'reserved')`, sig.ID, id, timestamp, sig.TimeMS, string(data)); err != nil {
		return err
	}
	// Keep the latest 128 decisions per credential. Grant creation, expiry,
	// revocation and the replay watermark outlive the rolling report history.
	if _, err = tx.Exec(`DELETE FROM model_reports WHERE grant_id=? AND source_at<(
 SELECT source_at FROM model_reports WHERE grant_id=? ORDER BY source_at DESC LIMIT 1 OFFSET 127)`, id, id); err != nil {
		return err
	}
	return tx.Commit()
}
