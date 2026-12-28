// Package portfolios owns one selected multi-market session and the accounts
// explicitly enabled for background work. Their ledgers remain independent.
package portfolios

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	"binance-trader/internal/config"
	"binance-trader/internal/profiles"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
	"binance-trader/internal/trading"
)

type Session struct {
	profiles.Profile
	Revision   string
	Desk       *trading.Desk
	Journal    *store.SQLiteStore
	Strategies *strategyx.SQLiteStore
	Limits     *AccountLimits
	Signals    *SignalMarks
}

type AccountInfo struct {
	profiles.Profile
	Available        bool   `json:"available"`
	Reason           string `json:"reason,omitempty"`
	Running          bool   `json:"running"`
	AutoTrade        bool   `json:"autoTrade"`
	Halted           bool   `json:"halted"`
	ManuallyPaused   bool   `json:"manuallyPaused"`
	EmergencyHalted  bool   `json:"emergencyHalted"`
	IdentityIssue    string `json:"identityIssue,omitempty"`
	OpenPositions    int    `json:"openPositions"`
	PendingOrders    int    `json:"pendingOrders"`
	ActiveStrategies int    `json:"activeStrategies"`
}

type Directory struct {
	ActiveID    string        `json:"activeId"`
	Revision    string        `json:"revision"`
	Accounts    []AccountInfo `json:"accounts"`
	LiveAllowed bool          `json:"liveAllowed"`
	Controlled  bool          `json:"controlled"`
	AutoTrade   bool          `json:"autoTrade"`
}

// Start must return a drain function. Draining ends new work and waits for
// already accepted orders, without cancelling a submitted exchange request.
type Start func(*Session) (drain func())

type Manager struct {
	// Prepare runs before stopping the current runner. Set it before Start.
	Prepare     func(id string) error
	mu          sync.Mutex
	current     atomic.Pointer[sessionSet]
	db          *store.Database
	reg         *profiles.Registry
	cfg         func() config.Config
	strategyDir string
	emitter     atomic.Pointer[func(string, string, any)]
	eligible    func(string) bool
	start       Start
	drains      map[string]func()
	closed      bool
}

func Open(db *store.Database, root, strategyDir string, cfg func() config.Config, emit func(string, any), eligible func(string) bool) (*Manager, error) {
	return open(db, root, strategyDir, cfg, emit, eligible, true)
}

// OpenForMigration runs the same preflight and imports but is not a service
// startup. It must never change the operator's last selection or startup mode.
func OpenForMigration(db *store.Database, root, strategyDir string, cfg func() config.Config) (*Manager, error) {
	return open(db, root, strategyDir, cfg, nil, nil, false)
}

func open(db *store.Database, root, strategyDir string, cfg func() config.Config, emit func(string, any), eligible func(string) bool, recordStartup bool) (*Manager, error) {
	c := cfg()
	if !trading.Enabled(c) {
		return nil, errors.New("未启用多市场交易")
	}
	if busy, err := db.HasExposure("legacy"); err != nil || busy {
		return nil, errors.New("旧通道有持仓、风险锁或未决记录，请先用原通道核账")
	}
	reg, err := profiles.Open(db.SQL(), root, c.Execution.Mode)
	if err != nil {
		return nil, err
	}
	m := &Manager{
		db: db, reg: reg, cfg: cfg, strategyDir: strategyDir, eligible: eligible,
		drains: make(map[string]func()),
	}
	if emit != nil {
		// The compatibility callback lacks account identity. Do not publish
		// another desk's events as if they belonged to the selected account.
		m.SetEmitter(func(id, kind string, v any) {
			if state := m.current.Load(); state != nil && state.active.ID == id {
				emit(kind, v)
			}
		})
	}
	id, err := reg.Selected()
	if err != nil {
		return nil, err
	}
	p, err := reg.Get(id)
	if err != nil {
		return nil, err
	}
	// Only a changed startup setting chooses its default account. A service
	// restarted with the same .env must resume the user's selected account.
	previous, err := reg.StartupMode()
	if err != nil {
		return nil, err
	}
	startup := c.Execution.Mode
	if os.Getenv("BT_EXEC_MODE") != "" {
		startup = "env:" + startup
	}
	// A missing startup record (older database or interrupted first boot)
	// cannot establish that a cross-environment selection is still intended.
	if previous != startup && p.Mode != c.Execution.Mode {
		if !p.Background {
			if err = m.checkFlat(p.ID); err != nil {
				return nil, fmt.Errorf("启动环境变化，请先在原账户核账，%w", err)
			}
		}
		p, err = reg.Get("default-" + c.Execution.Mode)
		if err != nil {
			return nil, err
		}
	}
	if err = m.restore(p); err != nil {
		return nil, err
	}
	if recordStartup {
		if err = m.reg.CommitStartup(m.Active().ID, startup); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// RecordLegacyStartup makes the next multi-market boot honor its configured
// environment, even when it matches the one used before the legacy run.
func RecordLegacyStartup(db *store.Database) error {
	return profiles.RecordLegacyStartup(db.SQL())
}

// Check even when the operator starts the old read-only/legacy channel.
func CheckOtherLive(db *store.Database, selected string) error {
	required, err := liveExposures(db, selected)
	if err != nil {
		return err
	}
	if len(required) > 0 {
		return errUnmanaged
	}
	return nil
}

var errUnmanaged = errors.New("其他实盘账户仍有未结清记录，请使用原账户核账")

func liveExposures(db *store.Database, selected string) (map[string]bool, error) {
	rows, err := db.SQL().Query(`SELECT account_id FROM snapshots WHERE kind='portfolio' AND mode='live' AND account_id<>?`, selected)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	required := make(map[string]bool)
	for _, id := range ids {
		busy, err := db.HasExposure(id)
		if err != nil {
			return nil, errUnmanaged
		}
		if busy {
			required[id] = true
		}
	}
	return required, nil
}

func (m *Manager) SQL() *sql.DB { return m.db.SQL() }

func liveAllowed(c config.Config, p config.Permissions) bool {
	return p.Controlled && c.Binance.LiveTrading && c.Binance.MultiMarket
}

// CanDisableLive also checks flat live desks, which can still accept work.
// The caller holds the selection gate through the settings commit.
func (m *Manager) CanDisableLive() error {
	for _, s := range m.Running() {
		if s.Mode == trading.Live {
			return errors.New("仍有实盘账户在运行，请先切换到模拟账户并关闭所有实盘账户的后台运行")
		}
	}
	return nil
}

func (m *Manager) permits(id, mode string) error {
	c := m.cfg()
	p := c.AccountPermissions(id)
	switch mode {
	case trading.Paper:
		return nil
	case trading.Live:
		if !liveAllowed(c, p) {
			return errors.New("请在「设置 → 操作授权」设置控制口令并开启实盘准入")
		}
	case trading.Demo:
		if !p.Controlled {
			return errors.New("请先在「设置 → 操作授权」设置控制口令")
		}
		if c.Binance.PortfolioMargin {
			return errors.New("官方模拟不支持组合保证金")
		}
	default:
		return errors.New("账户环境无效")
	}
	return nil
}

func scoped(c config.Config, p profiles.Profile) config.Config {
	if c.Permissions != nil {
		c.AccountID = p.ID
	}
	c.Execution.Mode = p.Mode
	c.Binance.LiveTrading = p.Mode == trading.Live && c.Binance.LiveTrading
	if p.Capital > 0 {
		c.Risk.CapitalUSDT = p.Capital
	}
	return c
}

func (m *Manager) defaults(mode string) (string, string) {
	if mode == trading.Demo {
		return os.Getenv("BINANCE_DEMO_API_KEY"), os.Getenv("BINANCE_DEMO_API_SECRET")
	}
	c := m.cfg()
	return os.Getenv(c.Binance.APIKeyEnv), os.Getenv(c.Binance.APISecretEnv)
}

func (m *Manager) checkPublicName(name string) error {
	name = strings.TrimSpace(name)
	for _, mode := range []string{trading.Demo, trading.Live} {
		key, secret := m.defaults(mode)
		if name != "" && (name == key || name == secret) {
			return errors.New("请勿将账户凭据用作账户名称")
		}
	}
	return nil
}

// Include imported accounts even when their original credentials are no longer
// exported. Never create two independent ledgers for the same known key.
func (m *Manager) distinct(key, secret string) error {
	for _, mode := range []string{trading.Demo, trading.Live} {
		k, s := m.defaults(mode)
		if key == k || secret == s {
			return errors.New("密钥已由默认账户使用")
		}
		raw, err := m.db.Account("default-" + mode).LoadPortfolio()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		same, err := profiles.MatchesDefault(raw, mode, key)
		if err != nil {
			return err
		}
		if same {
			return errors.New("密钥已绑定原有账本，请使用对应默认账户")
		}
	}
	return nil
}

func (m *Manager) credentials(p profiles.Profile) (string, string, error) {
	if p.Archived {
		return "", "", errors.New("账户已归档")
	}
	if err := m.permits(p.ID, p.Mode); err != nil {
		return "", "", err
	}
	if p.Mode == trading.Paper {
		return "", "", nil
	}
	if !p.Default {
		key, secret, err := m.reg.Credentials(p.ID)
		if err != nil || key == "" || secret == "" {
			return "", "", errors.New("账户凭据无法解密")
		}
		return key, secret, m.distinct(key, secret)
	}
	key, secret := m.defaults(p.Mode)
	if key == "" || secret == "" {
		return "", "", errors.New("默认账户未配置密钥，请在账户管理中添加账户")
	}
	if err := m.reg.CheckCredentials(key, secret); err != nil {
		return "", "", err
	}
	other := trading.Demo
	if p.Mode == trading.Demo {
		other = trading.Live
	}
	if k, s := m.defaults(other); key == k || secret == s {
		return "", "", errors.New("官方模拟与实盘不能共用密钥")
	}
	if b, err := m.db.Account(p.ID).LoadPortfolio(); err == nil {
		if match, err := profiles.MatchesDefault(b, p.Mode, key); err != nil || !match {
			return "", "", errors.New("当前默认密钥与原账本不匹配")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", err
	}
	return key, secret, nil
}

func (m *Manager) openSession(p profiles.Profile) (*Session, error) {
	key, secret, err := m.credentials(p)
	if err != nil {
		return nil, err
	}
	journal := m.db.Account(p.ID)
	limits, err := loadLimits(m.db.SQL(), p.ID)
	if err != nil {
		return nil, err
	}
	emit := func(kind string, value any) {
		if send := m.emitter.Load(); send != nil {
			(*send)(p.ID, kind, value)
		}
	}
	desk, err := trading.NewWithKeys(func() config.Config { return limits.Apply(scoped(m.cfg(), p)) }, "", journal, emit, key, secret)
	if err != nil {
		return nil, err
	}
	desk.SetEligible(m.eligible)
	if p.Mode != trading.Paper {
		desk.RequireIdentity(func(uid int64) error {
			return m.reg.VerifyIdentity(p.ID, p.Mode, uid, true)
		})
	}
	lib, err := strategyx.NewSQLiteStore(m.db.SQL(), m.strategyDir, p.ID)
	if err != nil {
		return nil, err
	}
	return &Session{Profile: p, Revision: newRevision(), Desk: desk, Journal: journal, Strategies: lib, Limits: limits, Signals: &SignalMarks{}}, nil
}

func newRevision() string {
	var nonce [16]byte
	rand.Read(nonce[:])
	return hex.EncodeToString(nonce[:])
}

func (m *Manager) List() (Directory, error) {
	state := m.current.Load()
	s := state.active
	c := m.cfg()
	v := Directory{ActiveID: s.ID, Revision: s.Revision}
	ps, err := m.reg.List()
	if err != nil {
		return v, err
	}
	counts, err := strategyx.EnabledCounts(m.db.SQL())
	if err != nil {
		return v, err
	}
	for _, p := range ps {
		if p.Archived {
			v.Accounts = append(v.Accounts, AccountInfo{Profile: p, Reason: "已归档"})
			continue
		}
		grants := c.AccountPermissions(p.ID)
		row := AccountInfo{Profile: p, Available: true, ActiveStrategies: counts[p.ID],
			AutoTrade: p.Mode == trading.Paper || grants.Controlled && grants.AutoTrade}
		if p.ID == s.ID {
			v.Controlled, v.LiveAllowed, v.AutoTrade = grants.Controlled, liveAllowed(c, grants), row.AutoTrade
			if c.Permissions == nil {
				// Older callers expose one service-wide signed switch here.
				v.AutoTrade = grants.AutoTrade
			}
		}
		if running := state.byID[p.ID]; running != nil {
			risk := running.Desk.RiskSnapshot()
			row.Running, row.Halted = true, risk.Halted
			_, row.ManuallyPaused = risk.Locks["manual"]
			_, row.EmergencyHalted = risk.Locks["emergency"]
			row.IdentityIssue = risk.Locks["identity"]
			row.OpenPositions, row.PendingOrders = len(risk.Positions), len(risk.Pending)
		}
		if _, _, err = m.credentials(p); err != nil {
			row.Available = false
			row.Reason = err.Error()
		} else if p.Background && !row.Running {
			row.Available = false
			row.Reason = "后台账户未能恢复，请核对原账本、凭据和服务器日志"
		}
		v.Accounts = append(v.Accounts, row)
	}
	return v, nil
}

func (m *Manager) Create(name, mode string, capital float64, key, secret string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errClosed
	}
	if err := m.checkPublicName(name); err != nil {
		return err
	}
	if err := m.permits(m.Active().ID, mode); err != nil {
		return err
	}
	if mode != trading.Paper {
		if key == "" || secret == "" {
			return errors.New("请提供完整密钥")
		}
		if err := m.distinct(key, secret); err != nil {
			return err
		}
	}
	_, err := m.reg.Create(name, mode, capital, key, secret)
	return err
}

func (m *Manager) Rename(id, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errClosed
	}
	if err := m.checkPublicName(name); err != nil {
		return err
	}
	if err := m.reg.Rename(id, name); err != nil {
		return err
	}
	if active := m.current.Load().byID[id]; active != nil {
		next := *active
		next.Name = strings.TrimSpace(name)
		m.replace(&next)
	}
	return nil
}

func (m *Manager) checkFlat(id string) error {
	busy, err := m.db.HasExposure(id)
	if err != nil || busy {
		return errors.New("存在持仓、未决委托或待核对资产，请先核账")
	}
	return nil
}

func (m *Manager) Archive(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errClosed
	}
	if m.Active().ID == id {
		return errors.New("请先切换到其他账户")
	}
	if m.current.Load().byID[id] != nil {
		return errors.New("请先关闭该账户的后台运行")
	}
	if err := m.checkFlat(id); err != nil {
		return err
	}
	tx, err := m.db.SQL().Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	counts, err := strategyx.EnabledCounts(tx)
	if err != nil {
		return err
	}
	if counts[id] > 0 {
		return errors.New("请先在该账户停用已启用的策略，再归档账户")
	}
	if err = m.reg.ArchiveTx(tx, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (m *Manager) Test(ctx context.Context, id string) (string, error) {
	m.mu.Lock()
	p, err := m.reg.Get(id)
	if err != nil {
		m.mu.Unlock()
		return "", err
	}
	k, s, err := m.credentials(p)
	m.mu.Unlock()
	if err != nil {
		return "", err
	}
	if p.Mode == trading.Paper {
		if err = m.db.SQL().PingContext(ctx); err != nil {
			return "", err
		}
		return "本地数据库可用，模拟交易无需签名", nil
	}
	return trading.ProbeIdentity(ctx, scoped(m.cfg(), p), k, s, func(uid int64) error {
		return m.reg.VerifyIdentity(p.ID, p.Mode, uid, false)
	})
}

func (m *Manager) Backup() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, err := m.db.Backup()
	return err
}
