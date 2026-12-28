package api

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/labstack/echo/v4"
)

// commandScope 在读完并校验请求后接管指令。HTTP 处理函数仍同步等待同一笔
// 操作，断开或重连都不会新增执行或重试。每个交易所调用仍受适配器超时约束。
type commandScope struct {
	mu      sync.Mutex
	root    context.Context
	cancel  context.CancelFunc
	pending sync.WaitGroup
}

func (s *Server) acceptCommand(c echo.Context) (context.Context, func(), error) {
	return s.acceptTimed(c, 2*time.Minute)
}

func (s *Server) acceptTimed(c echo.Context, timeout time.Duration) (context.Context, func(), error) {
	g := &s.commands
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.root.Err() != nil {
		return nil, nil, echo.NewHTTPError(http.StatusServiceUnavailable, "服务正在关闭，未受理指令")
	}
	if c.Request().Context().Err() != nil {
		return nil, nil, echo.NewHTTPError(http.StatusRequestTimeout, "请求在受理前已断开")
	}
	g.pending.Add(1)
	if timeout == 0 {
		return g.root, g.pending.Done, nil
	}
	ctx, cancel := context.WithTimeout(g.root, timeout)
	return ctx, func() { cancel(); g.pending.Done() }, nil
}

// StopCommands 停机时禁止再接单。等待执行器交还账本后才能关闭持久化文件。
func (s *Server) StopCommands() {
	g := &s.commands
	g.mu.Lock()
	g.cancel()
	g.mu.Unlock()
	g.pending.Wait()
}
