package market

import (
	"context"
	"encoding/json"
	"log/slog"
	"math/rand"
	"sort"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"binance-trader/internal/model"
)

func (f *BinanceFeed) streamURL(stream string) string {
	return strings.TrimRight(f.getCfg().Binance.WSBase, "/") + "/ws/" + stream
}

func dialWS(ctx context.Context, url string) (*websocket.Conn, error) {
	d := websocket.Dialer{HandshakeTimeout: 15 * time.Second}
	c, _, err := d.DialContext(ctx, url, nil)
	if err != nil {
		return nil, err
	}
	c.SetReadDeadline(time.Now().Add(60 * time.Second))
	c.SetPongHandler(func(string) error {
		return c.SetReadDeadline(time.Now().Add(60 * time.Second))
	})
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for range t.C {
			_ = c.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.WriteMessage(websocket.PingMessage, []byte("ping")); err != nil {
				return
			}
		}
	}()
	return c, nil
}

type miniTickerMsg struct {
	Symbol string `json:"s"`
	Close  string `json:"c"`
	Volume string `json:"v"`
}

// 注意：必须同时声明大写 B/A 数量字段。encoding/json 大小写不敏感匹配时，
// 仅有小写 b/a 标签会把数量字段 B/A 也吞进价格字段（后写覆盖），导致盘口价格错位。
type bookTickerMsg struct {
	Symbol string `json:"s"`
	Bid    string `json:"b"`
	BidQty string `json:"B"`
	Ask    string `json:"a"`
	AskQty string `json:"A"`
}

func closeQuiet(c *websocket.Conn) {
	if c != nil {
		_ = c.Close()
	}
}

// RunWS 全市场精简 ticker 双连接热备：主断或 23h50m 轮换时切备用连接。
// getSymbols 返回当前监控池币种，供 bookLoop 组合订阅盘口。
func (f *BinanceFeed) RunWS(ctx context.Context, onTick func(model.Tick), onBook func(symbol string, bid, ask float64), getSymbols func() []string, onStatus func(string)) {
	url := f.streamURL("!miniTicker@arr")
	errCh := make(chan *websocket.Conn, 4) // 携带连接身份：区分主/备/已被替换的旧连接
	rotate := time.NewTimer(23*time.Hour + 50*time.Minute)
	defer rotate.Stop()

	connect := func() (*websocket.Conn, error) {
		c, err := dialWS(ctx, url)
		if err != nil {
			return nil, err
		}
		go f.readMiniLoop(ctx, c, onTick, errCh)
		return c, nil
	}
	spawn := func() *websocket.Conn {
		backoff := time.Second
		for ctx.Err() == nil {
			c, err := connect()
			if err == nil {
				onStatus("connected")
				return c
			}
			onStatus("reconnecting")
			slog.Warn("binance ws dial failed, backing off", "err", err, "backoff", backoff)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(backoff + time.Duration(rand.Int63n(500))*time.Millisecond):
			}
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
		return nil
	}

	active := spawn()
	if active == nil {
		return
	}
	standby := spawn()
	go f.bookLoop(ctx, onBook, getSymbols)

	for {
		select {
		case <-ctx.Done():
			closeQuiet(active)
			closeQuiet(standby)
			return
		case <-rotate.C:
			slog.Info("binance ws 24h rotation: promoting standby")
			old := active
			active = standby
			standby = spawn()
			closeQuiet(old)
			rotate.Reset(23*time.Hour + 50*time.Minute)
		case dead := <-errCh:
			if dead == standby {
				slog.Warn("binance ws standby connection lost, redialing standby")
				standby = spawn()
				continue
			}
			if dead != active {
				continue // 已被替换的旧连接（如轮换时主动关闭）迟到，忽略
			}
			slog.Warn("binance ws active connection lost, promoting standby")
			onStatus("reconnecting")
			old := active
			active = standby
			if active == nil {
				active = spawn()
			}
			standby = spawn()
			closeQuiet(old)
			rotate.Reset(23*time.Hour + 50*time.Minute)
		}
	}
}

func (f *BinanceFeed) readMiniLoop(ctx context.Context, c *websocket.Conn, onTick func(model.Tick), errCh chan<- *websocket.Conn) {
	for {
		_, data, err := c.ReadMessage()
		if err != nil {
			select {
			case errCh <- c:
			default:
			}
			return
		}
		now := time.Now()
		var arr []miniTickerMsg
		if json.Unmarshal(data, &arr) == nil {
			for _, m := range arr {
				f.emitMini(m, now, onTick)
			}
			continue
		}
		var one miniTickerMsg
		if json.Unmarshal(data, &one) == nil && one.Symbol != "" {
			f.emitMini(one, now, onTick)
		}
	}
}

func (f *BinanceFeed) emitMini(m miniTickerMsg, now time.Time, onTick func(model.Tick)) {
	px := parseF(m.Close)
	if px <= 0 || m.Symbol == "" {
		return
	}
	cum := parseF(m.Volume)
	f.mu.Lock()
	prev := f.cumVol[m.Symbol]
	f.cumVol[m.Symbol] = cum
	f.mu.Unlock()
	delta := cum - prev
	if delta < 0 || prev == 0 {
		delta = 0
	}
	onTick(model.Tick{Symbol: m.Symbol, Price: px, VolDelta: delta, TS: now})
}

func symHash(syms []string) string {
	cp := append([]string{}, syms...)
	sort.Strings(cp)
	return strings.Join(cp, ",")
}

// bookLoop 用组合流订阅监控池内币种的 bookTicker（全市场 !bookTicker@arr
// 在 spot 数据镜像上无推送，组合单币种流两端（vision/主站、现货/合约）均可用）。
// 监控池变更时自动重连换订阅。
func (f *BinanceFeed) bookLoop(ctx context.Context, onBook func(string, float64, float64), getSymbols func() []string) {
	backoff := time.Second
	for ctx.Err() == nil {
		var syms []string
		if getSymbols != nil {
			syms = getSymbols()
		}
		if len(syms) == 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			continue
		}
		parts := make([]string, len(syms))
		for i, s := range syms {
			parts[i] = strings.ToLower(s) + "@bookTicker"
		}
		url := strings.TrimRight(f.getCfg().Binance.WSBase, "/") + "/stream?streams=" + strings.Join(parts, "/")
		c, err := dialWS(ctx, url)
		if err != nil || c == nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
			continue
		}
		backoff = time.Second
		anchor := symHash(syms)
		done := make(chan struct{})
		go func(conn *websocket.Conn, anchor string) {
			t := time.NewTicker(30 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-done:
					return
				case <-ctx.Done():
					return
				case <-t.C:
					if getSymbols != nil && symHash(getSymbols()) != anchor {
						closeQuiet(conn)
						return
					}
				}
			}
		}(c, anchor)
		for ctx.Err() == nil {
			_, data, err := c.ReadMessage()
			if err != nil {
				break
			}
			f.emitBook(data, onBook)
		}
		close(done)
		closeQuiet(c)
	}
}

func (f *BinanceFeed) emitBook(data []byte, onBook func(string, float64, float64)) {
	var combined struct {
		Data bookTickerMsg `json:"data"`
	}
	if json.Unmarshal(data, &combined) == nil && combined.Data.Symbol != "" {
		onBook(combined.Data.Symbol, parseF(combined.Data.Bid), parseF(combined.Data.Ask))
		return
	}
	var arr []bookTickerMsg
	if json.Unmarshal(data, &arr) == nil {
		for _, m := range arr {
			onBook(m.Symbol, parseF(m.Bid), parseF(m.Ask))
		}
		return
	}
	var one bookTickerMsg
	if json.Unmarshal(data, &one) == nil && one.Symbol != "" {
		onBook(one.Symbol, parseF(one.Bid), parseF(one.Ask))
	}
}
