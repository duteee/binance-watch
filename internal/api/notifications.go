package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"binance-trader/internal/notify"
	"github.com/labstack/echo/v4"
)

// Account ownership is derived under accountGuard. Only the dedicated
// channel editor accepts credentials. Tests cannot supply arbitrary text.
func (s *Server) SetNotifications(center *notify.Center) {
	scope := func(c echo.Context) (string, string) {
		c.Response().Header().Set("Cache-Control", "no-store")
		if s.accounts != nil {
			session := s.accounts.Active()
			return session.ID, session.Mode
		}
		mode := "off"
		if b := s.CurrentBroker(); b != nil {
			mode = b.Mode()
		}
		return "legacy", mode
	}
	fail := func(c echo.Context, err error) error {
		status := http.StatusBadRequest
		if errors.Is(err, notify.ErrConflict) {
			status = http.StatusPreconditionFailed
		}
		if errors.Is(err, notify.ErrUnavailable) {
			status = http.StatusServiceUnavailable
		}
		return jsonErr(c, status, err.Error())
	}
	s.e.GET("/api/notifications", func(c echo.Context) error {
		account, _ := scope(c)
		view, err := center.View(account)
		if err != nil {
			return fail(c, err)
		}
		return c.JSON(http.StatusOK, view)
	})
	s.e.PUT("/api/notifications/channel", func(c echo.Context) error {
		account, _ := scope(c)
		r := c.Request()
		if !localOrTLS(r) || r.Header.Get("Origin") == "" || !validOrigin(r) {
			return jsonErr(c, 403, "请在本机或 HTTPS 连接上保存渠道")
		}
		var q *notify.ChannelInput
		decoder := json.NewDecoder(http.MaxBytesReader(c.Response(), r.Body, 128<<10))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&q) != nil || q == nil || decoder.Decode(new(any)) != io.EOF {
			return jsonErr(c, 400, "请核对渠道设置，证书不能超过 64 KiB")
		}
		_, done, err := s.acceptCommand(c)
		if err != nil {
			return err
		}
		defer done()
		if err := center.SaveChannel(account, *q); err != nil {
			return fail(c, err)
		}
		return c.JSON(200, map[string]bool{"ok": true})
	})
	s.e.DELETE("/api/notifications/channel", func(c echo.Context) error {
		account, _ := scope(c)
		q, err := accountPayload[struct {
			ID      string `json:"id"`
			Version int64  `json:"version"`
			Confirm string `json:"confirm"`
		}](c)
		if err != nil || q.ID == "" || q.Confirm != q.ID {
			return jsonErr(c, 400, "请明确确认删除渠道")
		}
		_, done, err := s.acceptCommand(c)
		if err != nil {
			return err
		}
		defer done()
		if err := center.DeleteChannel(account, q.ID, q.Version); err != nil {
			return fail(c, err)
		}
		return c.JSON(200, map[string]bool{"ok": true})
	})
	s.e.PUT("/api/notifications", func(c echo.Context) error {
		account, _ := scope(c)
		var q struct {
			Version *int64        `json:"version"`
			Rules   []notify.Rule `json:"rules"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(c.Response(), c.Request().Body, 128<<10))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&q) != nil || decoder.Decode(new(any)) != io.EOF || q.Version == nil || q.Rules == nil {
			return jsonErr(c, 400, "请提供订阅列表和当前版本，请求最多 128 KiB")
		}
		if err := center.Save(account, notify.Settings{Version: *q.Version, Rules: q.Rules}); err != nil {
			return fail(c, err)
		}
		return c.JSON(http.StatusOK, map[string]int64{"version": *q.Version + 1})
	})
	s.e.POST("/api/notifications/test", func(c echo.Context) error {
		account, mode := scope(c)
		q, err := accountPayload[struct {
			Channel string `json:"channel"`
			Confirm string `json:"confirm"`
		}](c)
		if err != nil || q.Channel == "" || q.Confirm != q.Channel {
			return jsonErr(c, 400, "请明确确认测试渠道")
		}
		if err = center.Test(account, mode, q.Channel); err != nil {
			return fail(c, err)
		}
		return c.JSON(http.StatusAccepted, map[string]string{"state": "queued"})
	})
}
