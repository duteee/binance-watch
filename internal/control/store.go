// Package control owns the terminal's authorization and per-account trading
// grants. No SQLite access, password derivation or locks on the order path.
package control

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"binance-trader/internal/config"
)

var (
	ErrDenied = errors.New("操作未授权，请在「设置 → 操作授权」解锁")
	ErrStale  = errors.New("授权设置已更新，请刷新后重新确认")
	ErrWrite  = errors.New("授权设置保存失败，原设置继续生效")
	ErrSlow   = errors.New("尝试过于频繁，请稍后重试")
)

type settings struct {
	Version        int64
	Salt, Verifier []byte
	Live           *bool
	Proxy          string
	Accounts       map[string]config.Permissions
}
type snapshot struct {
	settings
	session string
}

type Store struct {
	db       *sql.DB
	defaults config.Permissions
	legacy   string
	state    atomic.Pointer[snapshot]
	edit     sync.Mutex
	login    sync.Mutex
	failed   int
	until    time.Time
}

func Open(db *sql.DB) (*Store, error) {
	s := &Store{db: db, legacy: config.LegacyControlToken(), defaults: config.LegacyPermissions()}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS terminal_control(id INTEGER PRIMARY KEY CHECK(id=1), value BLOB NOT NULL)`); err != nil {
		return nil, err
	}
	v := &snapshot{session: newSession()}
	var raw []byte
	err := db.QueryRow("SELECT value FROM terminal_control WHERE id=1").Scan(&raw)
	if err == nil {
		if json.Unmarshal(raw, &v.settings) != nil || v.Version < 1 || v.Accounts == nil ||
			(len(v.Verifier) != 0 && (len(v.Verifier) != 32 || len(v.Salt) != 16)) || (len(v.Verifier) == 0 && len(v.Salt) > 0) {
			return nil, errors.New("授权记录无效，请检查数据库备份")
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	s.state.Store(v)
	return s, nil
}

func newSession() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func equal(a, b string) bool                 { return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
func (s *Store) configured(v *snapshot) bool { return len(v.Verifier) > 0 || s.legacy != "" }
func (s *Store) Configured() bool            { return s.configured(s.state.Load()) }
func (s *Store) valid(v *snapshot, bearer string) bool {
	return s.configured(v) && (equal(v.session, bearer) || len(v.Verifier) == 0 && equal(s.legacy, bearer))
}
func (s *Store) Valid(bearer string) bool { return s.valid(s.state.Load(), bearer) }
func (s *Store) Version() int64           { return s.state.Load().Version }
func (s *Store) Permissions(account string) config.Permissions {
	v := s.state.Load()
	p, ok := v.Accounts[account]
	if !ok {
		p = s.defaults
	}
	p.Controlled = s.configured(v)
	return p
}

// Apply is also used before restoring background sessions. Private proxy
// approval is tied to the exact proxy approved when live access was enabled.
func (s *Store) Apply(c *config.Config) {
	v := s.state.Load()
	c.Permissions = s.Permissions
	if !c.Binance.MultiMarket || v.Live == nil {
		return
	}
	c.Binance.LiveTrading = *v.Live
	if *v.Live && v.Proxy != "" {
		c.ApproveProxy(v.Proxy)
	}
}

func derive(password string, salt []byte) ([]byte, error) {
	return pbkdf2.Key(sha256.New, password, salt, 600000, 32)
}

// Password verification runs only on explicit unlock. A fresh in-memory
// bearer is generated at server startup and on each password rotation.
func (s *Store) Unlock(password string) (string, error) {
	if !s.login.TryLock() {
		return "", ErrSlow
	}
	defer s.login.Unlock()
	if time.Now().Before(s.until) {
		return "", ErrSlow
	}
	v := s.state.Load()
	ok := equal(s.legacy, password)
	if len(v.Verifier) > 0 {
		digest, err := derive(password, v.Salt)
		ok = err == nil && subtle.ConstantTimeCompare(digest, v.Verifier) == 1
		clear(digest)
	}
	if !ok {
		s.failed++
		if s.failed >= 5 {
			s.until = time.Now().Add(15 * time.Second)
			s.failed = 0
		}
		return "", errors.New("控制口令不正确")
	}
	s.failed = 0
	if s.state.Load().session != v.session {
		return "", ErrDenied
	}
	return v.session, nil
}

func (s *Store) commit(n snapshot) error {
	n.Version++
	if n.Accounts == nil {
		n.Accounts = map[string]config.Permissions{}
	}
	raw, err := json.Marshal(n.settings)
	if err != nil {
		return ErrWrite
	}
	res, err := s.db.Exec(`INSERT INTO terminal_control VALUES(1,?) ON CONFLICT(id) DO UPDATE SET value=excluded.value`, raw)
	if err != nil {
		return ErrWrite
	}
	if count, err := res.RowsAffected(); err != nil || count != 1 {
		return ErrWrite
	}
	s.state.Store(&n)
	return nil
}

// First use and rotation share the same lock so two anonymous requests can
// never replace each other. A rotation retires any legacy bootstrap token.
func (s *Store) Password(version int64, bearer, password string) (string, error) {
	s.edit.Lock()
	defer s.edit.Unlock()
	n := *s.state.Load()
	if s.configured(&n) && !s.valid(&n, bearer) {
		return "", ErrDenied
	}
	if version != n.Version {
		return "", ErrStale
	}
	if utf8.RuneCountInString(password) < 12 || len(password) > 256 || password != strings.TrimSpace(password) {
		return "", errors.New("控制口令至少 12 个字符，首尾不能留空格，最长 256 字节")
	}
	n.Salt = make([]byte, 16)
	rand.Read(n.Salt)
	var err error
	n.Verifier, err = derive(password, n.Salt)
	if err != nil {
		return "", ErrWrite
	}
	n.session = newSession()
	if err = s.commit(n); err != nil {
		return "", err
	}
	return n.session, nil
}

func (s *Store) editSettings(version int64, bearer string, change func(*settings) error) error {
	s.edit.Lock()
	defer s.edit.Unlock()
	n := *s.state.Load()
	if !s.valid(&n, bearer) {
		return ErrDenied
	}
	if n.Version != version {
		return ErrStale
	}
	if err := change(&n.settings); err != nil {
		return err
	}
	return s.commit(n)
}

func (s *Store) SetLive(version int64, bearer string, enabled bool, proxy string) error {
	return s.editSettings(version, bearer, func(n *settings) error {
		n.Live = &enabled
		n.Proxy = proxy
		return nil
	})
}

func (s *Store) SetPermissions(version int64, bearer, account, mode string, p config.Permissions) error {
	return s.editSettings(version, bearer, func(n *settings) error {
		if account == "" || mode != "live" && mode != "demo" {
			return errors.New("请选择官方模拟或实盘账户")
		}
		if p.P2PMerchant && !p.P2PAgent || mode != "live" && (p.P2PAgent || p.P2PMerchant) {
			return errors.New("商家操作需要实盘 P2P 权限")
		}
		n.Accounts = maps.Clone(n.Accounts)
		if n.Accounts == nil {
			n.Accounts = map[string]config.Permissions{}
		}
		n.Accounts[account] = p
		return nil
	})
}
