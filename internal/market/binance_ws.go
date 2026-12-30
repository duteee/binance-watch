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
	"binance-trader/internal/util"
)

func (f *BinanceFeed) streamURL(stream string) string {
	return strings.TrimRight(f.getCfg().Binance.WSBase, "/") + f.adapter().wsPrefix + "/ws/" + stream
}

// combinedURL 组合流订阅 URL（期货带 /market 前缀走新端点，其余市场 legacy 路径）。
func (f *BinanceFeed) combinedURL(parts []string) string {
	return strings.TrimRight(f.getCfg().Binance.WSBase, "/") + f.adapter().wsPrefix + "/stream?streams=" + strings.Join(parts, "/")
}

// dialWS 建立 WS 连接并开启 30 秒 Ping 保活；读超时 60 秒，由 Pong 回复续期。
// 按配置（market.wsCompression，默认开）在握手时提议 permessage-deflate：协商成功则
// 服务端下行帧压缩传输（gorilla 自动解压），省流量；服务端拒绝则自动回退明文，行为不变。
func (f *BinanceFeed) dialWS(ctx context.Context, url string) (*websocket.Conn, error) {
	return f.dialSourceWS(ctx, url, streamTrafficSource(url))
}

func (f *BinanceFeed) dialSourceWS(ctx context.Context, url string, source trafficSource) (*websocket.Conn, error) {
	compression := f.getCfg().Market.WsCompression
	d := websocket.Dialer{HandshakeTimeout: 15 * time.Second, EnableCompression: compression, Proxy: f.proxy}
	if f.traffic != nil {
		d.NetDialContext = f.traffic.dial(source, nil)
	}
	c, resp, err := d.DialContext(ctx, url, nil)
	if err != nil {
		if resp != nil && resp.Body != nil {
			resp.Body.Close()
		}
		return nil, f.connectionError(ctx, "WebSocket", err)
	}
	if compression {
		ext := ""
		if resp != nil {
			ext = resp.Header.Get("Sec-WebSocket-Extensions")
		}
		if strings.Contains(ext, "permessage-deflate") {
			if f.wsCompLogged.CompareAndSwap(false, true) {
				slog.Info("ws permessage-deflate negotiated", "extensions", ext)
			}
		} else if f.wsCompWarned.CompareAndSwap(false, true) {
			slog.Warn("ws permessage-deflate NOT negotiated by server, falling back to plain frames", "extensions", ext)
		}
	}
	c.SetReadDeadline(time.Now().Add(60 * time.Second))
	c.SetPongHandler(func(string) error {
		return c.SetReadDeadline(time.Now().Add(60 * time.Second))
	})
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := c.WriteControl(websocket.PingMessage, []byte("ping"), time.Now().Add(10*time.Second)); err != nil {
					return
				}
			}
		}
	}()
	return c, nil
}

// tickerMsg 完整 24h Ticker（!ticker@arr）。必须声明全部大小写同名字段，
// 否则 encoding/json 大小写不敏感匹配会让数量/时间字段覆盖价格字段。
type tickerMsg struct {
	Symbol         string `json:"s"`
	LastPrice      string `json:"c"`
	CloseTime      int64  `json:"C"`
	Volume         string `json:"v"`
	BidPrice       string `json:"b"`
	BidQty         string `json:"B"`
	AskPrice       string `json:"a"`
	AskQty         string `json:"A"`
	LastQty        string `json:"Q"`
	PriceChange    string `json:"p"`
	PriceChangePct string `json:"P"`
	WeightedAvg    string `json:"w"`
	PrevClose      string `json:"x"`
	OpenPrice      string `json:"o"`
	HighPrice      string `json:"h"`
	LowPrice       string `json:"l"`
	QuoteVolume    string `json:"q"`
	OpenTime       int64  `json:"O"`
	FirstID        int64  `json:"F"`
	LastID         int64  `json:"L"`
	Count          int64  `json:"n"`
	EventName      string `json:"e"`
	Event          int64  `json:"E"`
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

// backoffStep 退避时长翻倍并封顶 30s（三处 WS 重连循环共用原地重复实现）。
func backoffStep(cur time.Duration) time.Duration {
	cur *= 2
	if cur > 30*time.Second {
		return 30 * time.Second
	}
	return cur
}

// waitBackoff 等待退避窗口（附 500ms 内随机抖动，避免多连接同时重试），
// ctx 取消时提前返回 false。
func waitBackoff(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d + time.Duration(rand.Int63n(500))*time.Millisecond):
		return true
	}
}

// watchPool 每 30 秒巡检监控池指纹：变化或连接年龄超过 maxAge（>0 时）即关连接，
// 触发上层以新订阅重连。done 关闭表示读循环已结束，巡检随之退出。
func watchPool(ctx context.Context, done <-chan struct{}, conn *websocket.Conn, anchor string, getSymbols func() []string, maxAge time.Duration) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	started := time.Now()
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
			if maxAge > 0 && time.Since(started) > maxAge {
				closeQuiet(conn)
				return
			}
		}
	}
}

// forEachCombinedMsg 组合流消息共用解包：data 对象优先，其次数组、单对象（兼容不同端点形态）。
func forEachCombinedMsg[T any](data []byte, valid func(T) bool, emit func(T)) {
	var combined struct {
		Data T `json:"data"`
	}
	if json.Unmarshal(data, &combined) == nil && valid(combined.Data) {
		emit(combined.Data)
		return
	}
	var arr []T
	if json.Unmarshal(data, &arr) == nil {
		for _, m := range arr {
			emit(m)
		}
		return
	}
	var one T
	if json.Unmarshal(data, &one) == nil && valid(one) {
		emit(one)
	}
}

// RunWS 按市场适配器分流价格流：
//   - arr 模式（币本位）：全市场完整 ticker 双连接热备，23h50m 主动轮换；
//   - 现货/杠杆组合订阅 @ticker；
//   - U 本位、期权分片订阅 /public 盘口，盘口失效通知 onBook(symbol, 0, 0)。
//     U 本位价格与成交量来自独立的 /market @miniTicker，期权由上层采样盘口中间价。
//
// getSymbols 返回当前监控池币种，供组合订阅使用。
func (f *BinanceFeed) RunWS(ctx context.Context, onTick func(model.Tick), onBook func(symbol string, bid, ask float64), getSymbols func() []string, onStatus func(string)) {
	if u := f.getCfg().Market.Universe; u == "futures" || u == "options" {
		f.runDerivativeWS(ctx, onTick, onBook, getSymbols, onStatus, BookDemand{})
		return
	}
	go f.bookLoop(ctx, onBook, getSymbols)
	switch f.adapter().tickerMode {
	case "arr":
		f.runArrTicker(ctx, onTick, onStatus)
	case "combined":
		f.tickerCombinedLoop(ctx, onTick, getSymbols, onStatus)
	}
}

// runArrTicker 全市场完整 ticker 双连接热备：主断切备、备断只补备、已被替换旧连接的迟到错误忽略。
func (f *BinanceFeed) runArrTicker(ctx context.Context, onTick func(model.Tick), onStatus func(string)) {
	url := f.streamURL(f.adapter().tickerStream)
	frames := make(chan arrTickerFrame)
	rotate := time.NewTimer(23*time.Hour + 50*time.Minute)
	defer rotate.Stop()

	// 仅主连接的可用性影响状态。补拨备用连接时可能仍在正常收价。
	spawn := func(initial bool) *websocket.Conn {
		backoff := time.Second
		for ctx.Err() == nil {
			c, err := f.dialWS(ctx, url)
			if err == nil {
				return c
			}
			if initial {
				onStatus("reconnecting")
			}
			slog.Warn("binance ws dial failed, backing off", "err", err, "backoff", backoff)
			if !waitBackoff(ctx, backoff) {
				return nil
			}
			backoff = backoffStep(backoff)
		}
		return nil
	}

	active := spawn(true)
	if active == nil {
		return
	}
	onStatus("connected")
	go readTickerLoop(ctx, active, frames)
	standbyCh := make(chan *websocket.Conn)
	var standby *websocket.Conn
	dialingStandby := false
	triggerStandby := func() {
		if dialingStandby || standby != nil {
			return
		}
		dialingStandby = true
		go func() {
			c := spawn(false)
			select {
			case standbyCh <- c:
			case <-ctx.Done():
				closeQuiet(c)
			}
		}()
	}
	triggerStandby()

	for {
		select {
		case <-ctx.Done():
			closeQuiet(active)
			closeQuiet(standby)
			return
		case c := <-standbyCh:
			if c == nil {
				continue // 取消期间拨号退出
			}
			go readTickerLoop(ctx, c, frames)
			dialingStandby = false
			if active == nil {
				active = c
				onStatus("connected")
				triggerStandby()
			} else {
				standby = c
			}
		case <-rotate.C:
			slog.Info("binance ws 24h rotation: promoting standby")
			if standby != nil {
				old := active
				active = standby
				standby = nil
				closeQuiet(old)
			}
			triggerStandby()
			rotate.Reset(23*time.Hour + 50*time.Minute)
		case frame := <-frames:
			// 备连接持续读帧保持热备。由同一循环串行切换身份和发布，
			// 不让旧连接或尚未晋升的备连接更新成交量、盘口或价格时钟。
			if !frame.failed {
				if frame.conn == active {
					f.emitTickerMsgAt(frame.data, frame.received, onTick)
				}
				continue
			}
			dead := frame.conn
			closeQuiet(dead)
			if dead == standby {
				slog.Warn("binance ws standby connection lost, redialing standby")
				standby = nil
				triggerStandby()
				continue
			}
			if dead != active {
				continue // 已被替换的旧连接（如轮换时主动关闭）迟到，忽略
			}
			slog.Warn("binance ws active connection lost, promoting standby")
			active = standby
			standby = nil
			// 备用连接尚在拨号时，由 standbyCh 接手主连接。
			if active == nil {
				onStatus("reconnecting")
			}
			triggerStandby()
			rotate.Reset(23*time.Hour + 50*time.Minute)
		}
	}
}

type arrTickerFrame struct {
	conn     *websocket.Conn
	data     []byte
	received time.Time
	failed   bool
}

func readTickerLoop(ctx context.Context, c *websocket.Conn, frames chan<- arrTickerFrame) {
	for {
		_, data, err := c.ReadMessage()
		select {
		case frames <- arrTickerFrame{c, data, time.Now(), err != nil}:
		case <-ctx.Done():
			return
		}
		if err != nil {
			return
		}
	}
}

// 交易所事件时间只用于去重和判断差分是否有效，价格时钟沿用本机收包时间。
func (f *BinanceFeed) emitTicker(m tickerMsg, now time.Time, onTick func(model.Tick)) {
	px, validPrice := tickerNumber(m.LastPrice)
	cum, validVolume := tickerNumber(m.Volume)
	if !validPrice || px <= 0 || m.Symbol == "" {
		return
	}
	if !validVolume || cum < 0 {
		cum = 0 // 保留有效现价，待下一次有效累计量重新建立差分基准
	}
	f.mu.Lock()
	prev, tracked := f.cumVol[m.Symbol]
	last := f.tickerTime[m.Symbol]
	if f.poolSet && !tracked || m.Event > 0 && m.Event <= last {
		f.mu.Unlock()
		return
	}
	if f.tickerTime == nil {
		f.tickerTime = make(map[string]int64)
	}
	f.tickerTime[m.Symbol] = m.Event
	f.cumVol[m.Symbol] = cum
	f.mu.Unlock()
	// 跨越整个量比窗口后无法拆出近一分钟的成交，首帧只重建基准。
	delta := cum - prev
	if delta < 0 || prev == 0 || m.Event-last >= time.Minute.Milliseconds() {
		delta = 0
	}
	onTick(model.Tick{Symbol: m.Symbol, Price: px, Bid: util.ParseFloat(m.BidPrice), Ask: util.ParseFloat(m.AskPrice), VolDelta: delta, TS: now})
}

func symHash(syms []string) string {
	cp := append([]string{}, syms...)
	sort.Strings(cp)
	return strings.Join(cp, ",")
}

// bookLoop 用组合流订阅全池币种的 bookTicker（全市场 !bookTicker@arr 在 spot
// 数据镜像上无推送，组合单币种流在镜像/主站与现货/合约均可用）。每 30 秒巡检
// 池指纹，变化即关闭当前连接并按新池重连换订阅；连接失败指数退避。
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
		url := f.combinedURL(parts)
		c, err := f.dialWS(ctx, url)
		if err != nil || c == nil {
			slog.Warn("bookTicker combined dial failed, backing off", "err", err, "streams", len(syms))
			if !waitBackoff(ctx, backoff) {
				return
			}
			backoff = backoffStep(backoff)
			continue
		}
		backoff = time.Second
		anchor := symHash(syms)
		done := make(chan struct{})
		go watchPool(ctx, done, c, anchor, getSymbols, 0)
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

// emitBook 解析组合流盘口消息（data 对象优先，其次数组/单对象，兼容不同端点形态）。
func (f *BinanceFeed) emitBook(data []byte, onBook func(string, float64, float64)) {
	forEachCombinedMsg(data,
		func(m bookTickerMsg) bool { return m.Symbol != "" },
		func(m bookTickerMsg) { onBook(m.Symbol, util.ParseFloat(m.Bid), util.ParseFloat(m.Ask)) })
}
