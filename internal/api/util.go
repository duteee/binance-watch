package api

import (
	"github.com/labstack/echo/v4"
)

func jsonErr(c echo.Context, status int, msg string) error {
	return c.JSON(status, echo.Map{"ok": false, "error": msg})
}
