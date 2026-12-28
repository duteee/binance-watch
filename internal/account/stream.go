package account

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

type userStream struct {
	*websocket.Conn
	broker *binance
	key    string
}

func (b *binance) lease(ctx context.Context, method string) (string, error) {
	var response struct{ ListenKey string }
	if err := b.request(ctx, method, "/fapi/v1/listenKey", nil, &response); err != nil {
		return "", err
	}
	if response.ListenKey == "" || strings.ContainsAny(response.ListenKey, "/ ?#") {
		return "", fmt.Errorf("用户流凭据无效")
	}
	return response.ListenKey, nil
}

func (b *binance) Subscribe(ctx context.Context) (Stream, error) {
	key, err := b.lease(ctx, http.MethodPost)
	if err != nil {
		return nil, err
	}
	d := websocket.Dialer{HandshakeTimeout: 10 * time.Second, Proxy: b.proxy}
	c, res, err := d.DialContext(ctx, b.ws+url.PathEscape(key), nil)
	if err != nil {
		if res != nil && res.Body != nil {
			res.Body.Close()
		}
		return nil, fmt.Errorf("用户数据流连接失败")
	}
	c.SetReadLimit(1 << 20)
	touch := func(string) error { return c.SetReadDeadline(time.Now().Add(40 * time.Second)) }
	c.SetPongHandler(touch)
	return &userStream{Conn: c, broker: b, key: key}, nil
}

func (s *userStream) Read() ([]byte, error) {
	if err := s.SetReadDeadline(time.Now().Add(40 * time.Second)); err != nil {
		return nil, err
	}
	_, raw, err := s.ReadMessage()
	return raw, err
}
func (s *userStream) Renew(ctx context.Context) error {
	key, err := s.broker.lease(ctx, http.MethodPut)
	if err != nil || key != s.key {
		return fmt.Errorf("用户数据流续期失败或编号变更")
	}
	return nil
}
func (s *userStream) ping() error {
	return s.WriteControl(websocket.PingMessage, nil, time.Now().Add(3*time.Second))
}

var expired = errors.New("用户流凭据已过期")

func (m *Monitor) watch(ctx context.Context) {
	wait := m.reconnect
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, 20*time.Second)
		s, err := m.source.Subscribe(attempt)
		cancel()
		if err == nil && s != nil {
			m.mu.Lock()
			m.connected = true
			m.streamErr = ""
			m.session++
			m.revision++
			m.mu.Unlock()
			m.RequestRefresh()
			m.notify()
			started := time.Now()
			m.listen(ctx, s)
			if time.Since(started) > time.Minute {
				wait = m.reconnect
			}
		}
		m.mu.Lock()
		if m.connected && ctx.Err() == nil {
			m.reviewLocked("用户流曾中断，重连及补录后请核对")
			wake(m.catchup)
		}
		m.connected = false
		if ctx.Err() == nil {
			m.streamErr = "正在重连并补录成交"
		}
		m.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		m.notify()
		if !pause(ctx, wait) {
			return
		}
		wait = min(30*time.Second, wait*2)
	}
}

func (m *Monitor) listen(ctx context.Context, s Stream) {
	// One reader and one writer per gorilla connection. HTTP keepalives run
	// separately so a failed read blocks entries without waiting on REST.
	session, cancel := context.WithCancel(ctx)
	fail := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for session.Err() == nil {
			data, err := s.Read()
			if err != nil || m.process(data) != nil {
				wake(fail)
				return
			}
		}
	}()
	renewDone := make(chan struct{})
	go func() {
		defer close(renewDone)
		ticker := time.NewTicker(m.renew)
		defer ticker.Stop()
		for {
			select {
			case <-session.Done():
				return
			case <-ticker.C:
				req, stop := context.WithTimeout(session, 10*time.Second)
				err := s.Renew(req)
				stop()
				if err != nil {
					wake(fail)
					return
				}
			}
		}
	}()
	defer func() {
		m.mu.Lock()
		m.streamErr = "用户流连接已关闭"
		m.mu.Unlock()
		cancel()
		_ = s.Close()
		<-done
		<-renewDone
	}()
	pulse := time.NewTicker(m.heartbeat)
	defer pulse.Stop()
	for {
		select {
		case <-session.Done():
			return
		case <-fail:
			return
		case <-pulse.C:
			if c, ok := s.(*userStream); ok {
				if err := c.ping(); err != nil {
					return
				}
			}
		}
	}
}

type privateMessage struct {
	Kind          string          `json:"e"`
	EventMS       int64           `json:"E"`
	TransactionMS int64           `json:"T"`
	Order         json.RawMessage `json:"o"`
	Account       json.RawMessage `json:"a"`
}

type orderUpdate struct {
	Execution    string `json:"x"`
	Status       string `json:"X"`
	Symbol       string `json:"s"`
	PositionSide string `json:"ps"`
	Side         string `json:"S"`
	ClientID     string `json:"c"`
	OrderID      int64  `json:"i"`
	TradeID      int64  `json:"t"`
	LastQty      string `json:"l"`
	LastPrice    string `json:"L"`
	Fee          string `json:"n"`
	Asset        string `json:"N"`
	Realized     string `json:"rp"`
	Time         int64  `json:"T"`
}

type accountUpdate struct {
	Reason   string `json:"m"`
	Balances []struct {
		Asset string `json:"a"`
		Delta string `json:"bc"`
	} `json:"B"`
}

func (m *Monitor) process(raw []byte) error {
	var msg privateMessage
	if json.Unmarshal(raw, &msg) != nil || msg.Kind == "" {
		return badData
	}
	if msg.Kind == "listenKeyExpired" {
		return expired
	}
	ms := msg.TransactionMS
	if ms == 0 {
		ms = msg.EventMS
	}
	if ms <= 0 {
		return badData
	}
	e := Event{TS: time.UnixMilli(ms).UTC(), Source: "WS"}
	switch msg.Kind {
	case "ORDER_TRADE_UPDATE":
		var o orderUpdate
		if json.Unmarshal(msg.Order, &o) != nil || o.Symbol == "" || o.OrderID <= 0 || o.Side != "BUY" && o.Side != "SELL" || o.PositionSide != "BOTH" || o.Execution == "" {
			return badData
		}
		e.Symbol, e.Side, e.OrderID, e.ClientID = o.Symbol, o.Side, o.OrderID, o.ClientID
		e.Kind, e.Reason = "ORDER", o.Status
		if o.Execution == "TRADE" {
			// l and L describe one trade. z and ap are cumulative and must not
			// be counted again on a partially-filled order.
			e.Kind, e.TradeID, e.Asset = "FILL", o.TradeID, o.Asset
			if o.Time > 0 {
				e.TS = time.UnixMilli(o.Time).UTC()
			}
			e.Qty, e.Price, e.Fee, e.Realized = number(o.LastQty), number(o.LastPrice), number(o.Fee), number(o.Realized)
		}
	case "ACCOUNT_UPDATE":
		var a accountUpdate
		if json.Unmarshal(msg.Account, &a) != nil || a.Reason == "" {
			return badData
		}
		e.Kind, e.Reason = "ACCOUNT", a.Reason
		if a.Reason == "FUNDING_FEE" {
			// The push lacks the income transaction ID. Keep a notice for the
			// operator and only book authoritative /income records.
			wake(m.catchup)
			if len(a.Balances) == 1 {
				row := a.Balances[0]
				e.Asset, e.Amount = row.Asset, number(row.Delta)
			}
		}
	case "MARGIN_CALL":
		e.Kind, e.Reason = "WARNING", "交易所追加保证金警报，需核对账户"
	case "ACCOUNT_CONFIG_UPDATE":
		e.Kind, e.Reason = "WARNING", "账户模式或杠杆有变更，需人工核对"
	case "CONDITIONAL_ORDER_TRIGGER_REJECT":
		e.Kind, e.Reason = "WARNING", "条件单触发被拒，请核对保护"
	case "ALGO_UPDATE":
		e.Kind, e.Reason = "ACCOUNT", "条件委托状态更新"
	default:
		// TRADE_LITE has no fee fields. Wait for ORDER_TRADE_UPDATE or REST.
		return nil
	}
	return m.record(e)
}
