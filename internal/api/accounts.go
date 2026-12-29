package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"

	"binance-trader/internal/control"
	"binance-trader/internal/execution"
	"binance-trader/internal/portfolios"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
	"binance-trader/internal/trading"
	"github.com/labstack/echo/v4"
)

const revisionHeader = "X-Account-Revision"

// SetLegacyBacktests persists reports for installations running only the
// original single-market execution channel.
func (s *Server) SetLegacyBacktests(db *sql.DB) error {
	return s.backtests.attach(db, "legacy")
}

func (s *Server) SetAccounts(m *portfolios.Manager) error {
	if m == nil {
		return errors.New("缺少账户服务")
	}
	prepare := func(id string) error {
		if _, exists := s.accountJobs.Load(id); exists {
			return nil
		}
		jobs := new(backtestJobs)
		if err := jobs.attach(m.SQL(), id); err != nil {
			return err
		}
		s.accountJobs.Store(id, jobs)
		return nil
	}
	if err := prepare(m.Active().ID); err != nil {
		return err
	}
	m.Prepare = prepare
	s.accounts = m
	s.e.Use(s.accountGuard)
	return nil
}

func (s *Server) currentBacktests() *backtestJobs {
	if s.accounts == nil {
		return &s.backtests
	}
	jobs, _ := s.accountJobs.Load(s.accounts.Active().ID)
	return jobs.(*backtestJobs)
}

// Pin ownership without blocking account changes during a long calculation.
func (s *Server) backtestScope(c echo.Context) (*backtestJobs, strategyx.StrategyStore, error) {
	s.accountGate.RLock()
	defer s.accountGate.RUnlock()
	if s.accounts != nil {
		rev := s.accounts.Active().Revision
		c.Response().Header().Set(revisionHeader, rev)
		if c.Request().Header.Get(revisionHeader) != rev {
			return nil, nil, echo.NewHTTPError(409, "账户已变化，请刷新后重新确认")
		}
	}
	return s.currentBacktests(), s.strategies(), nil
}

func (s *Server) manager() TradeManager {
	if s.accounts != nil {
		return s.accounts.Active().Desk
	}
	return s.mgr
}
func (s *Server) journal() store.Store {
	if s.accounts != nil {
		return s.accounts.Active().Journal
	}
	return s.store
}
func (s *Server) strategies() strategyx.StrategyStore {
	if s.accounts != nil {
		return s.accounts.Active().Strategies
	}
	return s.stratStore
}

func (s *Server) accountGuard(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		path := c.Path()
		if modelEndpoint(c) {
			// Model credentials pin their own running account, even in background.
			return next(c)
		}
		if path == "/ws" || path == "/api/health" || path == "/api/logs" || path == "/api/strategies/validate" || path == "/api/backtests" || path == "/api/backtests/membership" || strings.HasSuffix(path, "/klines") {
			return next(c)
		}
		// Never let a slow upload own the selection lock. Revalidate after
		// reading because another terminal may have switched in the meantime.
		r := c.Request()
		if r.Method != http.MethodGet && r.Body != nil {
			limit := int64(8 << 20)
			if strings.HasPrefix(path, "/api/notifications") {
				limit = 128 << 10
			}
			if strings.HasPrefix(path, "/api/accounts") || strings.HasPrefix(path, "/api/control/") || strings.HasPrefix(path, "/api/trading/") || strings.HasPrefix(path, "/api/models") {
				limit = 8192
			}
			body, err := io.ReadAll(http.MaxBytesReader(c.Response(), r.Body, limit))
			if err != nil {
				return jsonErr(c, 400, "账户操作请求过大或读取未完成")
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		var unlock func()
		if path == "/api/accounts/:id/activate" || path == "/api/accounts/:id/background" || path == "/api/control/live" {
			s.accountGate.Lock()
			unlock = s.accountGate.Unlock
		} else {
			s.accountGate.RLock()
			unlock = s.accountGate.RUnlock
		}
		// Handlers have selected the result before sending headers. A slow
		// consumer of a large report must not delay other account controls.
		release := sync.OnceFunc(unlock)
		defer release()
		c.Response().Before(release)
		revision := s.accounts.Active().Revision
		c.Response().Header().Set(revisionHeader, revision)
		if r.Method != http.MethodGet && path != "/api/control/unlock" && r.Header.Get(revisionHeader) != revision {
			return jsonErr(c, 409, "缺少当前账户版本或账户已切换，请刷新后重新确认")
		}
		// A password may have been set or rotated while the body was
		// uploading. Never carry the old authorization into a new command.
		if s.access != nil && r.Method != http.MethodGet && path != "/api/control/unlock" && s.access.Configured() && !s.access.Valid(bearer(r)) {
			return jsonErr(c, 403, control.ErrDenied.Error())
		}
		return next(c)
	}
}

type createAccount struct {
	Name    string  `json:"name"`
	Mode    string  `json:"mode"`
	Capital float64 `json:"capital"`
	Key     string  `json:"apiKey"`
	Secret  string  `json:"apiSecret"`
	Confirm string  `json:"confirm"`
}

type runConfirmation struct {
	Confirm  string `json:"confirm"`
	Revision string `json:"revision"`
}

// Only the fields defined for this action are valid. Decode into a pointer
// to distinguish a single empty JSON object from a null command.
func accountPayload[T any](c echo.Context) (*T, error) {
	var q *T
	decoder := json.NewDecoder(http.MaxBytesReader(c.Response(), c.Request().Body, 8192))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&q) != nil || q == nil || decoder.Decode(new(any)) != io.EOF {
		return nil, echo.NewHTTPError(400, "账户请求格式错误")
	}
	return q, nil
}

func (s *Server) accountRoutes(e *echo.Echo) {
	e.GET("/api/accounts", func(c echo.Context) error {
		if s.accounts == nil {
			return jsonErr(c, 409, "当前通道未启用账户管理")
		}
		dir, err := s.accounts.List()
		if err != nil {
			return jsonErr(c, 500, "读取账户目录失败")
		}
		c.Response().Header().Set("Cache-Control", "no-store")
		return c.JSON(200, dir)
	})
	e.POST("/api/accounts", s.profileCommand("create"))
	e.POST("/api/accounts/backup", s.profileCommand("backup"))
	for _, action := range []string{"rename", "test", "activate", "archive", "background", "pause"} {
		e.POST("/api/accounts/:id/"+action, s.profileCommand(action))
	}
}

func localOrTLS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return net.ParseIP(ip).IsLoopback() && (strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback())
}

func (s *Server) profileCommand(action string) echo.HandlerFunc {
	return func(c echo.Context) error {
		m := s.accounts
		if m == nil {
			return jsonErr(c, 409, "当前通道未启用账户管理")
		}
		c.Response().Header().Set("Cache-Control", "no-store")
		id := c.Param("id")
		ctx, done, err := s.acceptCommand(c)
		if err != nil {
			return err
		}
		defer done()
		var msg string
		var previous []*portfolios.Session
		if action == "activate" || action == "background" {
			previous = m.Running()
		}
		switch action {
		case "create":
			q, parseErr := accountPayload[createAccount](c)
			if parseErr != nil {
				return parseErr
			}
			if (q.Key != "" || q.Secret != "") && !localOrTLS(c.Request()) {
				return jsonErr(c, 403, "仅限本机或 HTTPS 连接在新增账户时提交凭据")
			}
			if q.Mode == trading.Live && q.Confirm != "live-create" {
				return jsonErr(c, 400, "请明确确认创建实盘账户")
			}
			err = m.Create(q.Name, q.Mode, q.Capital, q.Key, q.Secret)
		case "rename":
			q, parseErr := accountPayload[struct{ Name string }](c)
			if parseErr != nil {
				return parseErr
			}
			err = m.Rename(id, q.Name)
		case "test":
			if _, parseErr := accountPayload[struct{}](c); parseErr != nil {
				return parseErr
			}
			msg, err = m.Test(ctx, id)
		case "archive":
			q, parseErr := accountPayload[struct{ Confirm string }](c)
			if parseErr != nil {
				return parseErr
			}
			if q.Confirm != "archive" {
				return jsonErr(c, 400, "请确认归档")
			}
			err = m.Archive(id)
		case "activate":
			q, parseErr := accountPayload[struct {
				runConfirmation
				KeepLive bool `json:"keepLive"`
			}](c)
			if parseErr != nil {
				return parseErr
			}
			// Another tab may have just pinned or unpinned the live account
			// without changing the selected account's revision. Recheck the
			// effect that the operator acknowledged under the selection lock.
			from := m.Active()
			if q.KeepLive != (id != from.ID && from.Mode == trading.Live && from.Background) {
				return jsonErr(c, 409, "请重新核对切换后原实盘账户是否继续在后台运行")
			}
			err = m.Activate(ctx, id, q.Revision, q.Confirm)
			if err == nil {
				revision := m.Active().Revision
				c.Response().Header().Set(revisionHeader, revision)
				s.hub.BroadcastEvent("status", s.Status(ctx))
				s.hub.BroadcastAccountEvent(revision, "activeTargets", s.currentActiveTargets())
			}
		case "background":
			q, parseErr := accountPayload[struct {
				runConfirmation
				Enabled *bool `json:"enabled"`
			}](c)
			if parseErr != nil {
				return parseErr
			}
			if q.Enabled == nil {
				return jsonErr(c, 400, "请明确指定是否后台运行")
			}
			err = m.SetBackground(ctx, id, q.Revision, q.Confirm, *q.Enabled)
		case "pause":
			q, parseErr := accountPayload[runConfirmation](c)
			if parseErr != nil {
				return parseErr
			}
			if q.Revision != m.Active().Revision {
				return jsonErr(c, 409, "账户已变化，请刷新后再暂停")
			}
			err = errors.New("找不到运行中的目标账户")
			for _, target := range m.Running() {
				if target.ID != id {
					continue
				}
				if q.Confirm != "pause-"+target.Mode {
					return jsonErr(c, 400, "请核对暂停账户和交易环境")
				}
				err = target.Desk.PauseEntries("账户管理暂停开仓")
				msg = "已暂停新开仓，持仓和未决委托继续由后台管理"
				break
			}
		case "backup":
			if _, parseErr := accountPayload[struct{}](c); parseErr != nil {
				return parseErr
			}
			if m.Backup() != nil {
				err = errors.New("备份失败，请检查目录权限和磁盘空间")
			} else {
				msg = "已校验数据库备份，保存在服务器 data/backups 目录"
			}
		}
		if err != nil {
			return jsonErr(c, 409, err.Error())
		}
		if previous != nil && s.OnUniverseRefresh != nil && !slices.EqualFunc(previous, m.Running(), func(a, b *portfolios.Session) bool {
			return a.Desk == b.Desk
		}) {
			s.OnUniverseRefresh()
		}
		slog.Info("账户管理操作完成", "action", action, "target", id, "active", m.Active().ID)
		return c.JSON(200, echo.Map{"ok": true, "message": msg})
	}
}

// Market and routing settings are shared. Every desk must finish its previous
// routing operation before the single feed changes markets. The caller holds
// accountGate, and Running returns the desks in a stable order.
func (s *Server) withRoutingChange(apply func() (execution.Broker, error)) error {
	if s.accounts == nil {
		return s.manager().WithRoutingChange(apply)
	}
	running := s.accounts.Running()
	var lock func(int) error
	lock = func(i int) error {
		return running[i].Desk.WithRoutingChange(func() (execution.Broker, error) {
			if i+1 == len(running) {
				return apply()
			}
			return nil, lock(i + 1)
		})
	}
	if len(running) == 0 {
		return errors.New("没有可用账户")
	}
	return lock(0)
}
