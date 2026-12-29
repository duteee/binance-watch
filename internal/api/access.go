package api

import (
	"crypto/subtle"
	"net"
	"net/http"
	"net/url"
	"strings"

	"binance-trader/internal/control"
	"github.com/labstack/echo/v4"
)

func validOrigin(r *http.Request) bool {
	raw := r.Header.Get("Origin")
	if raw == "" {
		return true
	}
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && strings.EqualFold(u.Host, r.Host)
}

func sameOrigin(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		if !validOrigin(c.Request()) {
			return jsonErr(c, 403, "请求来源与交易终端不一致")
		}
		return next(c)
	}
}

// Install on the network listener. Local read-only use needs no credential.
// No authorization secrets are returned in configuration or accepted in URLs.
func ControlAccess(token string, liveEnabled bool) echo.MiddlewareFunc {
	return accessGuard(token, liveEnabled, nil)
}

func bearer(r *http.Request) string {
	v, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	return v
}

func accessGuard(token string, liveEnabled bool, auth *control.Store) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			r := c.Request()
			if modelEndpoint(c) {
				// Only these handlers authenticate an independent model credential.
				return next(c)
			}
			if isModelToken(bearer(r)) {
				return jsonErr(c, 403, control.ErrDenied.Error())
			}
			if r.URL.Path == "/api/health" {
				return next(c)
			}
			host, _, _ := net.SplitHostPort(r.RemoteAddr)
			local := net.ParseIP(host).IsLoopback()
			configured := token != ""
			if auth != nil {
				configured = auth.Configured()
				if r.Method == http.MethodPost && (c.Path() == "/api/control/unlock" || c.Path() == "/api/control/password" && !configured && local) {
					return next(c) // handler verifies origin, connection and current credentials
				}
			}
			// 草稿回测结果、消息订阅和外发正文仅对具备提交权限的调用方开放。
			controlled := r.Method != http.MethodGet || strings.HasPrefix(r.URL.Path, "/api/backtests/jobs") || c.Path() == "/api/notifications"
			if !local || (controlled && (liveEnabled || configured)) {
				valid := token != "" && subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(token)) == 1
				if auth != nil {
					valid = auth.Valid(bearer(r))
				}
				if !valid {
					return jsonErr(c, 403, control.ErrDenied.Error())
				}
			}
			return next(c)
		}
	}
}
