package api

import (
	"errors"
	"net"
	"net/http"
	"strings"

	"binance-trader/internal/config"
	"binance-trader/internal/control"
	"binance-trader/internal/trading"
	"github.com/labstack/echo/v4"
)

func directLocal(r *http.Request) bool {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return net.ParseIP(ip).IsLoopback() && (net.ParseIP(host).IsLoopback() || strings.EqualFold(host, "localhost")) &&
		r.Header.Get("X-Forwarded-For") == "" && r.Header.Get("Forwarded") == "" && r.Header.Get("X-Real-IP") == ""
}

type controlView struct {
	Version     int64              `json:"version"`
	Configured  bool               `json:"configured"`
	Authorized  bool               `json:"authorized"`
	Local       bool               `json:"local"`
	Account     string             `json:"account"`
	Mode        string             `json:"mode"`
	Live        bool               `json:"live"`
	Multi       bool               `json:"multi"`
	Proxy       string             `json:"proxy,omitempty"`
	Permissions config.Permissions `json:"permissions"`
}

func controlError(c echo.Context, err error) error {
	status := 400
	switch {
	case errors.Is(err, control.ErrDenied):
		status = 403
	case errors.Is(err, control.ErrStale):
		status = 412
	case errors.Is(err, control.ErrSlow):
		status = 429
	case errors.Is(err, control.ErrWrite):
		status = 503
	}
	return jsonErr(c, status, err.Error())
}

func (s *Server) SetControl(auth *control.Store, requireToken bool) {
	s.access = auth
	s.e.Use(accessGuard("", requireToken, auth))
	scope := func() (string, string) {
		if s.accounts != nil {
			a := s.accounts.Active()
			return a.ID, a.Mode
		}
		return "legacy", s.CurrentBroker().Mode()
	}
	group := s.e.Group("/api/control", func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Response().Header().Set("Cache-Control", "no-store")
			if c.Request().Method == http.MethodGet {
				return next(c)
			}
			if !localOrTLS(c.Request()) {
				return jsonErr(c, 403, "请在本机或 HTTPS 连接上操作")
			}
			_, done, err := s.acceptCommand(c)
			if err != nil {
				return err
			}
			defer done()
			return next(c)
		}
	})
	group.GET("", func(c echo.Context) error {
		account, mode := scope()
		v := controlView{Version: auth.Version(), Local: directLocal(c.Request()), Configured: auth.Configured(),
			Authorized: auth.Valid(bearer(c.Request())), Account: account, Mode: mode}
		if v.Authorized {
			cfg := s.cfg.Get()
			v.Multi = s.accounts != nil && cfg.Binance.MultiMarket
			v.Live = cfg.Binance.LiveTrading
			if proxy := cfg.Network().URL(); proxy != nil {
				v.Proxy = proxy.String()
			}
			v.Permissions = auth.Permissions(account)
			if mode != "live" {
				v.Permissions.P2PAgent = false
				v.Permissions.P2PMerchant = false
			}
		}
		return c.JSON(200, v)
	})
	group.POST("/unlock", func(c echo.Context) error {
		q, err := accountPayload[struct {
			Password string `json:"password"`
		}](c)
		if err != nil {
			return err
		}
		session, err := auth.Unlock(q.Password)
		if err != nil {
			return controlError(c, err)
		}
		return c.JSON(200, map[string]string{"session": session})
	})
	group.POST("/password", func(c echo.Context) error {
		r := c.Request()
		if !directLocal(r) || r.Header.Get("Origin") == "" || !validOrigin(r) || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			return jsonErr(c, 403, "请从本机地址打开交易终端设置控制口令")
		}
		q, err := accountPayload[struct {
			Version  *int64 `json:"version"`
			Password string `json:"password"`
		}](c)
		if err != nil || q.Version == nil {
			return jsonErr(c, 400, "请填写控制口令并核对设置版本")
		}
		session, err := auth.Password(*q.Version, bearer(r), q.Password)
		if err != nil {
			return controlError(c, err)
		}
		return c.JSON(200, map[string]string{"session": session})
	})
	group.PUT("/live", func(c echo.Context) error {
		q, err := accountPayload[struct {
			Version *int64 `json:"version"`
			Enabled *bool  `json:"enabled"`
			Confirm string `json:"confirm"`
			Proxy   string `json:"proxy"`
		}](c)
		if err != nil || q.Version == nil || q.Enabled == nil || q.Confirm != "live-access" {
			return jsonErr(c, 400, "请明确确认实盘准入变更")
		}
		cfg := s.cfg.Get()
		if s.accounts == nil || !cfg.Binance.MultiMarket {
			return jsonErr(c, 409, "当前交易通道不支持修改多账户实盘准入")
		}
		if *q.Enabled {
			address := ""
			if u := cfg.Network().URL(); u != nil {
				address = u.String()
			}
			if address != q.Proxy {
				return jsonErr(c, 409, "请确认实盘私有连接使用的代理地址")
			}
			cfg.ApproveProxy(address)
			if err := cfg.Network().CheckPrivate(trading.LivePrivateHosts(cfg.Binance.PortfolioMargin)...); err != nil {
				return jsonErr(c, 409, err.Error())
			}
		} else {
			if cfg.Execution.Mode == trading.Live {
				return jsonErr(c, 409, "默认启动环境为实盘，请先将默认启动环境改为模拟")
			}
			if err := s.accounts.CanDisableLive(); err != nil {
				return jsonErr(c, 409, err.Error())
			}
			q.Proxy = ""
		}
		if err := auth.SetLive(*q.Version, bearer(c.Request()), *q.Enabled, q.Proxy); err != nil {
			return controlError(c, err)
		}
		return c.JSON(200, map[string]bool{"ok": true})
	})
	group.PUT("/permission", func(c echo.Context) error {
		q, err := accountPayload[struct {
			Version *int64 `json:"version"`
			Name    string `json:"name"`
			Enabled *bool  `json:"enabled"`
			Confirm string `json:"confirm"`
		}](c)
		account, mode := scope()
		if err != nil || q.Version == nil || q.Enabled == nil || q.Confirm != mode+":"+account+":"+q.Name {
			return jsonErr(c, 400, "请明确确认当前账户和交易权限")
		}
		p := auth.Permissions(account)
		if mode != trading.Live {
			p.P2PAgent, p.P2PMerchant = false, false
		}
		options := map[string]*bool{
			"autoTrade": &p.AutoTrade, "borrow": &p.Borrow, "leverage": &p.Leverage,
			"optionShort": &p.OptionShort, "p2pAgent": &p.P2PAgent, "p2pMerchant": &p.P2PMerchant,
		}
		flag, ok := options[q.Name]
		if !ok || s.accounts == nil && q.Name != "autoTrade" {
			return jsonErr(c, 400, "当前交易通道不支持这项权限")
		}
		*flag = *q.Enabled
		if q.Name == "p2pAgent" && !*flag {
			p.P2PMerchant = false
		}
		if err := auth.SetPermissions(*q.Version, bearer(c.Request()), account, mode, p); err != nil {
			return controlError(c, err)
		}
		if s.accounts != nil && !*q.Enabled && (q.Name == "autoTrade" || q.Name == "borrow" || q.Name == "optionShort") {
			s.accounts.Active().Desk.RecheckStrategyEntries()
		}
		return c.JSON(200, map[string]bool{"ok": true})
	})
}
