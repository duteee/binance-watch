package account

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	restHost   = "fapi.binance.com"
	streamHost = "fstream.binance.com"
)

func LivePrivateHosts() []string { return []string{restHost, streamHost} }

// No order endpoints. Only listenKey uses a non-GET method.
type binance struct {
	rest, ws, key, secret string
	client                *http.Client
	proxy                 func(*http.Request) (*url.URL, error)
}

func newBinance(c Config) (*binance, error) {
	if c.APIKey == "" || c.Secret == "" {
		return nil, fmt.Errorf("账户监控凭据缺失")
	}
	rest, ws := strings.TrimRight(c.APIBase, "/"), strings.TrimRight(c.WSBase, "/")
	ws = strings.TrimSuffix(strings.TrimSuffix(ws, "/private/ws"), "/private")
	if rest == "" && ws == "" {
		rest = "https://" + restHost
		ws = "wss://" + streamHost
	}
	production := rest == "https://"+restHost && ws == "wss://"+streamHost
	sandbox := (rest == "https://testnet.binancefuture.com" || rest == "https://demo-fapi.binance.com") && ws == "wss://fstream.binancefuture.com"
	if !production && !sandbox && !(localBase(rest, "http") && localBase(ws, "ws")) {
		return nil, fmt.Errorf("账户 API 与用户流须为同一受支持环境")
	}
	if production {
		if err := c.Network.CheckPrivate(LivePrivateHosts()...); err != nil {
			return nil, err
		}
	}
	transport := c.Network.Transport(production)
	return &binance{
		rest: rest, ws: ws + "/private/ws/", key: c.APIKey, secret: c.Secret, proxy: transport.Proxy,
		client: &http.Client{
			Transport: transport, Timeout: 8 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func localBase(raw, scheme string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == scheme && net.ParseIP(u.Hostname()).IsLoopback() && u.User == nil && u.Path == "" && u.RawQuery == "" && u.Fragment == ""
}

func (b *binance) request(ctx context.Context, method, path string, query url.Values, out any) error {
	endpoint := b.rest + path
	if method == http.MethodGet {
		params := url.Values{}
		for k, v := range query {
			params[k] = v
		}
		params.Set("timestamp", strconv.FormatInt(time.Now().UnixMilli(), 10))
		params.Set("recvWindow", "5000")
		encoded := params.Encode()
		mac := hmac.New(sha256.New, []byte(b.secret))
		mac.Write([]byte(encoded))
		endpoint += "?" + encoded + "&signature=" + hex.EncodeToString(mac.Sum(nil))
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
	if err != nil {
		return fmt.Errorf("账户请求地址无效")
	}
	req.Header.Set("X-MBX-APIKEY", b.key)
	res, err := b.client.Do(req)
	// URL errors may include credentials or a signature. Do not wrap them.
	if err != nil {
		return fmt.Errorf("账户请求失败 %s", path)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("账户接口 %s 返回 HTTP %d", path, res.StatusCode)
	}
	const capBytes = 8 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, capBytes+1))
	if err != nil || len(data) > capBytes || json.Unmarshal(data, out) != nil {
		return fmt.Errorf("账户回报解析失败 %s", path)
	}
	return nil
}

var badData = errors.New("交易所账户回报不完整或存在无效数值")

func number(s string) float64 {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return math.NaN()
	}
	return v
}

func validNumbers(values ...float64) bool {
	for _, v := range values {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return true
}

func (b *binance) Snapshot(ctx context.Context) (Balances, error) {
	start := time.Now().UTC()
	var cfg struct{ DualSidePosition, MultiAssetsMargin, CanTrade *bool }
	if err := b.request(ctx, http.MethodGet, "/fapi/v1/accountConfig", nil, &cfg); err != nil {
		return Balances{}, err
	}
	if cfg.DualSidePosition == nil || cfg.MultiAssetsMargin == nil || cfg.CanTrade == nil {
		return Balances{}, badData
	}
	if *cfg.DualSidePosition || *cfg.MultiAssetsMargin {
		return Balances{}, fmt.Errorf("账户监控仅支持单向持仓和单资产保证金模式")
	}
	if !*cfg.CanTrade {
		return Balances{}, fmt.Errorf("交易所已禁止该账户交易")
	}
	var account struct {
		TotalWalletBalance, TotalMarginBalance, AvailableBalance, TotalInitialMargin, TotalMaintMargin string
		Assets                                                                                         []struct{ Asset, WalletBalance, MarginBalance, AvailableBalance, InitialMargin, MaintMargin string }
		Positions                                                                                      []struct{ Symbol, PositionSide, PositionAmt string }
	}
	if err := b.request(ctx, http.MethodGet, "/fapi/v3/account", nil, &account); err != nil {
		return Balances{}, err
	}
	var rows []struct {
		Symbol, PositionSide, PositionAmt, EntryPrice, MarkPrice, LiquidationPrice, UnrealizedProfit string
	}
	if err := b.request(ctx, http.MethodGet, "/fapi/v3/positionRisk", nil, &rows); err != nil {
		return Balances{}, err
	}
	if account.Positions == nil || rows == nil {
		return Balances{}, badData
	}
	snapshot := Balances{AsOf: start, Equity: number(account.TotalMarginBalance), Wallet: number(account.TotalWalletBalance),
		Available: number(account.AvailableBalance), InitialMargin: number(account.TotalInitialMargin), MaintenanceMargin: number(account.TotalMaintMargin), Positions: []Position{}}
	if account.Assets != nil {
		found := false
		for _, a := range account.Assets {
			if a.Asset != "USDT" {
				continue
			}
			if found {
				return Balances{}, badData
			}
			found = true
			snapshot.Wallet = number(a.WalletBalance)
			snapshot.Equity = number(a.MarginBalance)
			snapshot.Available = number(a.AvailableBalance)
			snapshot.InitialMargin = number(a.InitialMargin)
			snapshot.MaintenanceMargin = number(a.MaintMargin)
		}
		if !found {
			return Balances{}, badData
		}
	}
	expected := make(map[string]float64)
	for _, p := range account.Positions {
		q := number(p.PositionAmt)
		if p.Symbol == "" || !validNumbers(q) || p.PositionSide != "BOTH" {
			return Balances{}, badData
		}
		if q != 0 {
			if expected[p.Symbol] != 0 {
				return Balances{}, badData
			}
			expected[p.Symbol] = q
		}
	}
	for _, p := range rows {
		q := number(p.PositionAmt)
		if !validNumbers(q) || p.PositionSide != "BOTH" {
			return Balances{}, badData
		}
		if q == 0 {
			continue
		}
		if expected[p.Symbol] != q {
			return Balances{}, fmt.Errorf("账户与持仓快照数量不符，等待复核")
		}
		delete(expected, p.Symbol)
		pos := Position{Symbol: p.Symbol, Side: "LONG", Qty: math.Abs(q), EntryPrice: number(p.EntryPrice), MarkPrice: number(p.MarkPrice),
			LiquidationPrice: number(p.LiquidationPrice), Unrealized: number(p.UnrealizedProfit)}
		if q < 0 {
			pos.Side = "SHORT"
		}
		snapshot.Positions = append(snapshot.Positions, pos)
	}
	if len(expected) > 0 {
		return Balances{}, fmt.Errorf("强平风险快照遗漏持仓")
	}
	if err := normalize(&snapshot); err != nil {
		return Balances{}, err
	}
	return snapshot, nil
}

// Sanitize injected snapshots as strictly as network responses. Distances are
// directional: a mark already beyond liquidation has a negative buffer.
func normalize(s *Balances) error {
	if s.AsOf.IsZero() || !validNumbers(s.Wallet, s.Available, s.Equity, s.InitialMargin, s.MaintenanceMargin) || s.InitialMargin < 0 || s.MaintenanceMargin < 0 {
		return badData
	}
	s.MarginPct = 0
	if s.Equity > 0 {
		s.MarginPct = 100 * (s.InitialMargin / s.Equity)
	}
	s.Gross, s.MinLiquidationPct = 0, 0
	seen := map[string]bool{}
	for i := range s.Positions {
		p := &s.Positions[i]
		if p.Symbol == "" || seen[p.Symbol] || !strings.HasSuffix(p.Symbol, "USDT") || p.Side != "LONG" && p.Side != "SHORT" ||
			!validNumbers(p.Qty, p.EntryPrice, p.MarkPrice, p.LiquidationPrice, p.Unrealized) || p.Qty <= 0 || p.EntryPrice <= 0 || p.MarkPrice <= 0 || p.LiquidationPrice < 0 {
			return badData
		}
		seen[p.Symbol] = true
		s.Gross += p.Qty * p.MarkPrice
		p.LiquidationPct = 0
		if p.LiquidationPrice > 0 {
			p.LiquidationPct = 100 * (p.MarkPrice - p.LiquidationPrice) / p.MarkPrice
			if p.Side == "SHORT" {
				p.LiquidationPct = -p.LiquidationPct
			}
		}
		if !validNumbers(p.LiquidationPct) {
			return badData
		}
		if i == 0 || p.LiquidationPct < s.MinLiquidationPct {
			s.MinLiquidationPct = p.LiquidationPct
		}
	}
	if !validNumbers(s.Gross, s.MarginPct) {
		return badData
	}
	return nil
}

// requestWindow uses inclusive boundaries. Split a saturated page by event
// time rather than advancing past one timestamp shared by multiple trades.
func requestWindow[T any](ctx context.Context, b *binance, path, symbol string, start, end int64) ([]T, error) {
	const limit = 1000
	params := url.Values{"startTime": {strconv.FormatInt(start, 10)}, "endTime": {strconv.FormatInt(end, 10)}, "limit": {"1000"}}
	if symbol != "" {
		params.Set("symbol", symbol)
	}
	var rows []T
	if err := b.request(ctx, http.MethodGet, path, params, &rows); err != nil {
		return nil, err
	}
	if rows == nil {
		return nil, badData
	}
	if len(rows) < limit {
		return rows, nil
	}
	if start >= end {
		return nil, fmt.Errorf("单毫秒历史超过查询上限，需人工核账")
	}
	mid := start + (end-start)/2
	first, err := requestWindow[T](ctx, b, path, symbol, start, mid)
	if err != nil {
		return nil, err
	}
	rest, err := requestWindow[T](ctx, b, path, symbol, mid+1, end)
	if err != nil {
		return nil, err
	}
	return append(first, rest...), nil
}

func (b *binance) Trades(ctx context.Context, symbol string, start, end int64) ([]Event, error) {
	type trade struct {
		Symbol, Side, Price, Qty, Commission, CommissionAsset, RealizedPnL, PositionSide string
		ID, OrderID, Time                                                                int64
	}
	rows, err := requestWindow[trade](ctx, b, "/fapi/v1/userTrades", symbol, start, end)
	if err != nil {
		return nil, err
	}
	out := make([]Event, 0, len(rows))
	for _, t := range rows {
		if t.Symbol != symbol || t.Time < start || t.Time > end || t.PositionSide != "BOTH" {
			return nil, badData
		}
		out = append(out, Event{Kind: "FILL", TS: time.UnixMilli(t.Time).UTC(), Source: "REST", Symbol: t.Symbol, Side: t.Side, Qty: number(t.Qty), Price: number(t.Price), TradeID: t.ID, OrderID: t.OrderID, Asset: t.CommissionAsset, Fee: number(t.Commission), Realized: number(t.RealizedPnL)})
	}
	return out, nil
}

func (b *binance) Income(ctx context.Context, start, end int64) ([]Event, error) {
	type income struct {
		Symbol, Asset, IncomeType, Income string
		Time, TranID                      int64
		TradeID                           json.RawMessage
	}
	rows, err := requestWindow[income](ctx, b, "/fapi/v1/income", "", start, end)
	if err != nil {
		return nil, err
	}
	out := make([]Event, 0, len(rows))
	for _, r := range rows {
		switch r.IncomeType {
		case "FUNDING_FEE", "COMMISSION", "REALIZED_PNL":
		default:
			continue
		}
		if r.Time < start || r.Time > end || r.TranID == 0 || r.Asset == "" || !validNumbers(number(r.Income)) {
			return nil, badData
		}
		var tradeID int64
		if id := strings.Trim(string(r.TradeID), "\""); id != "" && id != "null" {
			tradeID, err = strconv.ParseInt(id, 10, 64)
			if err != nil {
				return nil, badData
			}
		}
		out = append(out, Event{Kind: r.IncomeType, TS: time.UnixMilli(r.Time).UTC(), Source: "REST", Symbol: r.Symbol, Asset: r.Asset, Amount: number(r.Income), TransactionID: r.TranID, TradeID: tradeID})
	}
	return out, nil
}
