package api

import (
	"time"

	"github.com/labstack/echo/v4"
)

func deadlineNowPlus() time.Time { return time.Now().Add(5 * time.Second) }

func jsonErr(c echo.Context, status int, msg string) error {
	return c.JSON(status, echo.Map{"ok": false, "error": msg})
}
