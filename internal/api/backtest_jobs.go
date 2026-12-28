package api

import (
	"context"
	"log/slog"
	"net/http"
	"regexp"
	"sync"

	"github.com/labstack/echo/v4"
)

const (
	maxRunningBacktests = 2
	maxRecentBacktests  = 8
	maxBacktestBytes    = 64 << 20
)

var backtestID = regexp.MustCompile("^[a-f0-9]{32}$")

type backtestInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Universe  string `json:"universe"`
	Symbol    string `json:"symbol,omitempty"`
	Interval  string `json:"interval"`
	Portfolio bool   `json:"portfolio"`
	StartedAt int64  `json:"startedAt"`
	State     string `json:"state"`
	Error     string `json:"error,omitempty"`
}

type backtestJob struct {
	info   backtestInfo
	cancel context.CancelFunc
	result []byte
	size   int
}

// 仅保留用户主动提交的任务，不保存草稿定义。每个账户的任务和结果独立。
type backtestJobs struct {
	mu     sync.Mutex
	recent []*backtestJob
	cache  *backtestCache
}

func (b *backtestJobs) start(parent context.Context, info backtestInfo) (context.Context, *backtestJob, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	running := 0
	for _, job := range b.recent {
		if job.info.ID == info.ID {
			return nil, nil, echo.NewHTTPError(http.StatusConflict, "回测已受理，请查看回测记录")
		}
		if job.cancel != nil {
			running++
		}
	}
	if running >= maxRunningBacktests {
		return nil, nil, echo.NewHTTPError(http.StatusTooManyRequests, "已有两项后台回测，请稍后再试")
	}
	info.State = "running"
	if b.cache != nil {
		if err := b.cache.start(info); err != nil {
			slog.Warn("无法保存回测任务", "err", err)
			return nil, nil, echo.NewHTTPError(http.StatusServiceUnavailable, "后台回测存储不可用")
		}
	}
	ctx, cancel := context.WithCancel(parent)
	job := &backtestJob{info: info, cancel: cancel}
	b.recent = append([]*backtestJob{job}, b.recent...)
	return ctx, job, nil
}

// 检查取消和提交结果使用同一把锁，成功取消的任务不会重新变成已完成。
func (b *backtestJobs) finish(ctx context.Context, job *backtestJob, data []byte, message string) string {
	// 压缩不占用 SQLite 的交易写连接，也不阻塞人工取消。
	var packed []byte
	if b.cache != nil && ctx.Err() == nil && message == "" && len(data) <= maxBacktestBytes && len(data) > 0 {
		packed = packBacktest(data)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if job.cancel == nil {
		return job.info.Error
	}
	switch {
	case ctx.Err() == context.Canceled:
		job.info.State, message = "cancelled", "回测已取消"
	case ctx.Err() == context.DeadlineExceeded:
		job.info.State, message = "failed", "回测超时"
	case message != "":
		job.info.State = "failed"
	case len(data) == 0:
		job.info.State, message = "failed", "回测缺少结果"
	case len(data) > maxBacktestBytes:
		job.info.State = "uncached"
	default:
		job.info.State, job.result, job.size = "completed", data, len(data)
	}
	job.info.Error = message
	job.cancel()
	job.cancel = nil
	// 完成顺序可能与提交顺序不同，优先保留刚完成的结果。
	ordered := []*backtestJob{job}
	for _, v := range b.recent {
		if v != job {
			ordered = append(ordered, v)
		}
	}
	b.recent = retainBacktests(ordered)
	if b.cache != nil {
		if job.info.State != "completed" {
			packed = nil
		}
		if err := b.cache.finish(job, packed, b.recent); err != nil {
			slog.Warn("回测结果未能持久化，仅保留在本进程", "err", err)
		} else {
			job.result = nil
		}
	}
	return message
}

func retainBacktests(ordered []*backtestJob) []*backtestJob {
	keep := make([]*backtestJob, 0, len(ordered))
	count, size := 0, 0
	for _, v := range ordered {
		if v.cancel == nil {
			if count >= maxRecentBacktests || size+v.size > maxBacktestBytes {
				continue
			}
			count++
			size += v.size
		}
		keep = append(keep, v)
	}
	return keep
}

func (s *Server) handleBacktestJobs(c echo.Context) error {
	b := s.currentBacktests()
	b.mu.Lock()
	rows := make([]backtestInfo, 0, len(b.recent))
	for _, job := range b.recent {
		rows = append(rows, job.info)
	}
	b.mu.Unlock()
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.JSON(http.StatusOK, rows)
}

func (s *Server) handleBacktestResult(c echo.Context) error {
	b := s.currentBacktests()
	data, err := b.result(c.Param("id"))
	if err != nil {
		return jsonErr(c, http.StatusServiceUnavailable, "回测结果读取失败")
	}
	if data == nil {
		return jsonErr(c, http.StatusNotFound, "无可用回测结果，请刷新记录")
	}
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.JSONBlob(http.StatusOK, data)
}

func (b *backtestJobs) result(id string) ([]byte, error) {
	b.mu.Lock()
	var size int
	for _, job := range b.recent {
		if job.info.ID == id && job.info.State == "completed" {
			if job.result != nil {
				data := job.result
				b.mu.Unlock()
				return data, nil
			}
			size = job.size
			break
		}
	}
	cache := b.cache
	b.mu.Unlock()
	if size > 0 && cache != nil {
		return cache.result(id, size)
	}
	return nil, nil
}

func (s *Server) handleCancelBacktest(c echo.Context) error {
	b := s.currentBacktests()
	b.mu.Lock()
	found := false
	for _, job := range b.recent {
		if job.info.ID == c.Param("id") && job.cancel != nil {
			job.cancel()
			found = true
			break
		}
	}
	b.mu.Unlock()
	if !found {
		return jsonErr(c, http.StatusConflict, "回测尚未受理或已结束，请查看回测记录")
	}
	return c.JSON(http.StatusAccepted, map[string]bool{"ok": true})
}
