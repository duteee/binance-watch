package api

import (
	"crypto/subtle"
	"net"
	"net/http"
	"net/url"
	"strings"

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
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			r := c.Request()
			if r.URL.Path == "/api/health" {
				return next(c)
			}
			host, _, _ := net.SplitHostPort(r.RemoteAddr)
			local := net.ParseIP(host).IsLoopback()
			// 已提交的草稿回测结果只对具备提交权限的调用方开放。
			controlled := r.Method != http.MethodGet || strings.HasPrefix(r.URL.Path, "/api/backtests/jobs")
			if !local || (controlled && (liveEnabled || token != "")) {
				if token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
					return jsonErr(c, 403, "操作需要控制令牌，请在风控中心授权")
				}
			}
			return next(c)
		}
	}
}
