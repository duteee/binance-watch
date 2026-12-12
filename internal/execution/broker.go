package execution

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
	"binance-trader/internal/util"
)

// Broker 订单执行抽象：策略/风控只依赖本接口，不感知通道实现。
type Broker interface {
	Mode() string
	// MarketOrder 市价下单，返回成交价与成交量。side: BUY/SELL。
	MarketOrder(ctx context.Context, symbol, side string, qty, refPrice float64) (filledPx, filledQty float64, err error)
	// PlaceTPSL 成交后挂止盈止损（现货 OCO / 合约条件单）；未启用实盘时为空操作（本地监控兜底）。
	PlaceTPSL(ctx context.Context, pos model.Position) error
	// CancelOpenOrders 平仓前撤销该币种在交易所的挂单（如现货 OCO 解锁余额、合约条件单防误触发）。
	CancelOpenOrders(ctx context.Context, symbol string) error
	// FetchPositions 拉取交易所当前真实持仓（合约持仓或现货余额），用于定时状态对账。
	FetchPositions(ctx context.Context) ([]model.ExchangePosition, error)
	BalanceUSDT(ctx context.Context) (float64, error)
}

// SmartBroker 支持滑点保护限价单（LIMIT_IOC）与价格步长规整的扩展通道接口。
type SmartBroker interface {
	SmartOrder(ctx context.Context, symbol, side string, qty, refPrice, tickSize float64) (filledPx, filledQty float64, err error)
}

func decimalsOf(step float64) int {
	if step <= 0 || step >= 1 {
		return 0
	}
	s := strconv.FormatFloat(step, 'f', -1, 64)
	if i := strings.IndexByte(s, '.'); i >= 0 {
		return len(s) - i - 1
	}
	return 0
}

func snapStep(v, step float64) float64 {
	d := decimalsOf(step)
	p := math.Pow10(d)
	return math.Round(v*p) / p
}

// RoundDown 按数量步长 LOT_SIZE 向下取整并消除浮点尾差。
func RoundDown(qty, step float64) float64 {
	if step <= 0 {
		return qty
	}
	return snapStep(math.Floor(qty/step+1e-9)*step, step)
}

// RoundPrice 按价格步长 PRICE_FILTER 取整（默认向下）并消除浮点尾差。
func RoundPrice(px, tick float64) float64 {
	if tick <= 0 {
		return px
	}
	return snapStep(math.Floor(px/tick+1e-9)*tick, tick)
}

// ---------- DisabledBroker（实盘未启用时的空通道：只拒单，不撮合） ----------

type DisabledBroker struct{}

func (b *DisabledBroker) Mode() string { return "off" }

func (b *DisabledBroker) BalanceUSDT(ctx context.Context) (float64, error) { return 0, nil }

func (b *DisabledBroker) PlaceTPSL(ctx context.Context, pos model.Position) error { return nil }

func (b *DisabledBroker) CancelOpenOrders(ctx context.Context, symbol string) error { return nil }

func (b *DisabledBroker) FetchPositions(ctx context.Context) ([]model.ExchangePosition, error) {
	return nil, nil
}

func (b *DisabledBroker) MarketOrder(ctx context.Context, symbol, side string, qty, refPrice float64) (float64, float64, error) {
	return 0, 0, fmt.Errorf("实盘未启用：需设置 liveTrading=true 并配置 BINANCE_API_KEY/BINANCE_API_SECRET 后重启")
}

// ---------- BinanceBroker（真实下单，默认禁用） ----------

type BinanceBroker struct {
	cfg     config.Config
	client  *http.Client
	apiKey  string
	secret  string
	enabled bool
	cidSeq  atomic.Int64
}

// NewBinanceBroker 启用条件：liveTrading=true 且环境变量中的密钥齐备。
// 密钥只从环境变量读取；任一条件不满足时 enabled=false，全部签名请求直接拒绝。
func NewBinanceBroker(cfg config.Config) *BinanceBroker {
	key := os.Getenv(cfg.Binance.APIKeyEnv)
	sec := os.Getenv(cfg.Binance.APISecretEnv)
	b := &BinanceBroker{cfg: cfg, client: &http.Client{Timeout: 15 * time.Second}, apiKey: key, secret: sec}
	// 安全硬约束：未显式开启 liveTrading 或缺密钥时拒绝一切真实下单。
	b.enabled = cfg.Binance.LiveTrading && key != "" && sec != "" && cfg.Execution.Mode == "live" &&
		(cfg.Market.Universe == "spot" || cfg.Market.Universe == "margin" || cfg.Market.Universe == "futures")
	return b
}

// Mode 仅在真实启用时报 live；禁用实例（缺密钥/未开实盘）报 off，避免状态层误判已实盘。
func (b *BinanceBroker) Mode() string {
	if b.enabled {
		return "live"
	}
	return "off"
}
func (b *BinanceBroker) Enabled() bool { return b.enabled }

func (b *BinanceBroker) sign(params url.Values) string {
	mac := hmac.New(sha256.New, []byte(b.secret))
	mac.Write([]byte(params.Encode()))
	return hex.EncodeToString(mac.Sum(nil))
}

// signedDo 统一签名请求（原 signedPost/signedGet 仅方法与参数载体不同，其余全重复）：
// 参数加毫秒时间戳后以 Secret 做 HMAC-SHA256，X-MBX-APIKEY 头携带 Key；
// 非 2xx 返回交易所错误原文（含响应体截断），由调用方记录或上抛。
func (b *BinanceBroker) signedDo(ctx context.Context, method, path string, params url.Values) ([]byte, error) {
	if !b.enabled {
		return nil, fmt.Errorf("live trading disabled: need BINANCE_API_KEY/SECRET + liveTrading=true + mode=live")
	}
	params.Set("timestamp", strconv.FormatInt(time.Now().UnixMilli(), 10))
	params.Set("signature", b.sign(params))
	base := strings.TrimRight(b.cfg.Binance.APIBase, "/")
	var req *http.Request
	var err error
	if method == http.MethodPost {
		req, err = http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(params.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
	} else {
		req, err = http.NewRequestWithContext(ctx, method, base+path+"?"+params.Encode(), nil)
	}
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-MBX-APIKEY", b.apiKey)
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("binance %s -> %d %s", path, resp.StatusCode, util.Trunc(string(body), 400))
	}
	return body, nil
}

func qtyStr(q float64) string {
	return strconv.FormatFloat(q, 'f', -1, 64)
}

type orderResp struct {
	OrderID     int64  `json:"orderId"`
	Symbol      string `json:"symbol"`
	Status      string `json:"status"`
	ExecutedQty string `json:"executedQty"`
	AvgPrice    string `json:"avgPrice"`
	CumQuote    string `json:"cumQuote,omitempty"`
}

func (b *BinanceBroker) nextClientOrderID() string {
	return fmt.Sprintf("bt-%d-%d", time.Now().UnixMilli(), b.cidSeq.Add(1))
}

// MarketOrder 按市价提交订单（兼容接口，内部委托 SmartOrder）。
func (b *BinanceBroker) MarketOrder(ctx context.Context, symbol, side string, qty, refPrice float64) (float64, float64, error) {
	return b.SmartOrder(ctx, symbol, side, qty, refPrice, 0)
}

// SmartOrder 统一实盘下单入口：携带幂等 newClientOrderId；当配置为 LIMIT_IOC 且
// MaxSlippageBps > 0 时按 refPrice±滑点上限提交 IOC 限价单防插针，否则提交 MARKET 单。
func (b *BinanceBroker) SmartOrder(ctx context.Context, symbol, side string, qty, refPrice, tickSize float64) (float64, float64, error) {
	if !b.enabled {
		return 0, 0, fmt.Errorf("live trading disabled")
	}
	p := url.Values{}
	p.Set("symbol", symbol)
	p.Set("side", side)
	p.Set("quantity", qtyStr(qty))
	p.Set("newClientOrderId", b.nextClientOrderID())

	useIOC := b.cfg.Execution.OrderType == "LIMIT_IOC" && b.cfg.Execution.MaxSlippageBps > 0 && refPrice > 0
	if useIOC {
		bps := float64(b.cfg.Execution.MaxSlippageBps) / 10000
		limitPx := refPrice * (1 + bps)
		if side == "SELL" {
			limitPx = refPrice * (1 - bps)
		}
		if tickSize > 0 {
			limitPx = RoundPrice(limitPx, tickSize)
		}
		if limitPx > 0 {
			p.Set("type", "LIMIT")
			p.Set("timeInForce", "IOC")
			p.Set("price", strconv.FormatFloat(limitPx, 'f', -1, 64))
		} else {
			useIOC = false
		}
	}
	if !useIOC {
		p.Set("type", "MARKET")
	}

	var path string
	switch b.cfg.Market.Universe {
	case "spot", "margin":
		path = "/api/v3/order"
	case "futures":
		path = "/fapi/v1/order"
	default:
		return 0, 0, fmt.Errorf("unsupported universe for trading: %s (monitoring only)", b.cfg.Market.Universe)
	}
	body, err := b.signedDo(ctx, http.MethodPost, path, p)
	if err != nil {
		return 0, 0, err
	}
	var r orderResp
	if err := json.Unmarshal(body, &r); err != nil {
		return 0, 0, err
	}
	px := util.ParseFloat(r.AvgPrice)
	fq := util.ParseFloat(r.ExecutedQty)
	if px <= 0 && fq > 0 && r.CumQuote != "" {
		px = util.ParseFloat(r.CumQuote) / fq
	}
	if fq <= 0 {
		return 0, 0, fmt.Errorf("order not filled: status=%s", r.Status)
	}
	slog.Info("live order filled", "symbol", symbol, "side", side, "type", p.Get("type"), "qty", fq, "price", px, "orderId", r.OrderID)
	return px, fq, nil
}

// PlaceTPSL 挂交易所侧止盈止损：现货/杠杆 OCO（需同时有有效止盈与止损价）、
// 合约按有效价位挂 reduceOnly 条件单。挂单失败只记日志，本地 TP/SL 监控始终兜底。
func (b *BinanceBroker) PlaceTPSL(ctx context.Context, pos model.Position) error {
	if !b.enabled {
		return nil
	}
	if pos.TPPrice <= 0 && pos.SLPrice <= 0 {
		return nil
	}
	qty := qtyStr(pos.Qty)
	if b.cfg.Market.Universe == "spot" || b.cfg.Market.Universe == "margin" {
		if pos.TPPrice <= 0 || pos.SLPrice <= 0 {
			return nil // OCO 需同时设置止盈与止损价，单边保护交由本地监控
		}
		stopLimit := RoundPrice(pos.SLPrice*0.99, pos.TickSize)
		if stopLimit <= 0 {
			stopLimit = pos.SLPrice * 0.99
		}
		// 现货多头 OCO：同一数量同时挂止盈限价与止损触发。
		p := url.Values{}
		p.Set("symbol", pos.Symbol)
		p.Set("side", "SELL")
		p.Set("quantity", qty)
		p.Set("price", strconv.FormatFloat(pos.TPPrice, 'f', -1, 64))
		p.Set("stopPrice", strconv.FormatFloat(pos.SLPrice, 'f', -1, 64))
		p.Set("stopLimitPrice", strconv.FormatFloat(stopLimit, 'f', -1, 64))
		p.Set("stopLimitTimeInForce", "GTC")
		_, err := b.signedDo(ctx, http.MethodPost, "/api/v3/orderList/oco", p)
		if err != nil {
			slog.Warn("OCO placement failed (local TP/SL monitor remains active)", "symbol", pos.Symbol, "err", err)
		}
		return err
	}
	if b.cfg.Market.Universe != "futures" {
		return fmt.Errorf("unsupported universe for TP/SL: %s", b.cfg.Market.Universe)
	}
	// U 本位合约：止盈/止损条件单 reduceOnly。
	closeSide := "BUY"
	if pos.Side == "LONG" {
		closeSide = "SELL"
	}
	for _, o := range []struct {
		typ string
		px  float64
	}{
		{"TAKE_PROFIT_MARKET", pos.TPPrice},
		{"STOP_MARKET", pos.SLPrice},
	} {
		if o.px <= 0 {
			continue
		}
		p := url.Values{}
		p.Set("symbol", pos.Symbol)
		p.Set("side", closeSide)
		p.Set("type", o.typ)
		p.Set("quantity", qty)
		p.Set("stopPrice", strconv.FormatFloat(o.px, 'f', -1, 64))
		p.Set("reduceOnly", "true")
		if _, err := b.signedDo(ctx, http.MethodPost, "/fapi/v1/order", p); err != nil {
			slog.Warn("futures TP/SL placement failed", "symbol", pos.Symbol, "type", o.typ, "err", err)
		}
	}
	return nil
}

// CancelOpenOrders 平仓前撤掉交易所现存挂单（现货释放 OCO 锁定余额，合约清理条件单）。
func (b *BinanceBroker) CancelOpenOrders(ctx context.Context, symbol string) error {
	if !b.enabled {
		return nil
	}
	p := url.Values{}
	p.Set("symbol", symbol)
	var path string
	switch b.cfg.Market.Universe {
	case "spot", "margin":
		path = "/api/v3/openOrders"
	case "futures":
		path = "/fapi/v1/allOpenOrders"
	default:
		return nil
	}
	_, err := b.signedDo(ctx, http.MethodDelete, path, p)
	if err != nil && strings.Contains(err.Error(), "-2011") {
		return nil // 现货无挂单时返回 -2011 Unknown order，视为已无挂单
	}
	return err
}

func (b *BinanceBroker) BalanceUSDT(ctx context.Context) (float64, error) {
	if !b.enabled {
		return 0, nil
	}
	if b.cfg.Market.Universe == "spot" || b.cfg.Market.Universe == "margin" {
		body, err := b.signedDo(ctx, http.MethodGet, "/api/v3/account", url.Values{})
		if err != nil {
			return 0, err
		}
		var acc struct {
			Balances []struct {
				Asset  string `json:"asset"`
				Free   string `json:"free"`
				Locked string `json:"locked"`
			} `json:"balances"`
		}
		if err := json.Unmarshal(body, &acc); err != nil {
			return 0, err
		}
		for _, bal := range acc.Balances {
			if bal.Asset == "USDT" {
				return util.ParseFloat(bal.Free), nil
			}
		}
		return 0, nil
	}
	body, err := b.signedDo(ctx, http.MethodGet, "/fapi/v2/account", url.Values{})
	if err != nil {
		return 0, err
	}
	var acc struct {
		TotalWalletBalance string `json:"totalWalletBalance"`
	}
	if err := json.Unmarshal(body, &acc); err != nil {
		return 0, err
	}
	return util.ParseFloat(acc.TotalWalletBalance), nil
}

// FetchPositions 查询交易所当前真实持仓（futures 查 positionRisk，spot/margin 查账户非零资产余额）。
func (b *BinanceBroker) FetchPositions(ctx context.Context) ([]model.ExchangePosition, error) {
	if !b.enabled {
		return nil, nil
	}
	if b.cfg.Market.Universe == "futures" {
		body, err := b.signedDo(ctx, http.MethodGet, "/fapi/v2/positionRisk", url.Values{})
		if err != nil {
			return nil, err
		}
		var rows []struct {
			Symbol      string `json:"symbol"`
			PositionAmt string `json:"positionAmt"`
			EntryPrice  string `json:"entryPrice"`
		}
		if err := json.Unmarshal(body, &rows); err != nil {
			return nil, err
		}
		var out []model.ExchangePosition
		for _, r := range rows {
			amt := util.ParseFloat(r.PositionAmt)
			if amt == 0 {
				continue
			}
			side := "LONG"
			if amt < 0 {
				side = "SHORT"
				amt = -amt
			}
			out = append(out, model.ExchangePosition{
				Symbol: r.Symbol, Side: side, Qty: amt, EntryPrice: util.ParseFloat(r.EntryPrice),
			})
		}
		return out, nil
	}
	if b.cfg.Market.Universe == "spot" || b.cfg.Market.Universe == "margin" {
		body, err := b.signedDo(ctx, http.MethodGet, "/api/v3/account", url.Values{})
		if err != nil {
			return nil, err
		}
		var acc struct {
			Balances []struct {
				Asset  string `json:"asset"`
				Free   string `json:"free"`
				Locked string `json:"locked"`
			} `json:"balances"`
		}
		if err := json.Unmarshal(body, &acc); err != nil {
			return nil, err
		}
		var out []model.ExchangePosition
		for _, bal := range acc.Balances {
			if bal.Asset == "USDT" {
				continue
			}
			qty := util.ParseFloat(bal.Free) + util.ParseFloat(bal.Locked)
			if qty <= 0 {
				continue
			}
			out = append(out, model.ExchangePosition{
				Symbol: bal.Asset + "USDT", Side: "SPOT", Qty: qty,
			})
		}
		return out, nil
	}
	return nil, nil
}
