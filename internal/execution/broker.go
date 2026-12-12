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
	BalanceUSDT(ctx context.Context) (float64, error)
}

// RoundDown 按数量步长 LOT_SIZE 向下取整。
func RoundDown(qty, step float64) float64 {
	if step <= 0 {
		return qty
	}
	return math.Floor(qty/step) * step
}

// RoundPrice 按价格步长 PRICE_FILTER 取整（默认向下）。
func RoundPrice(px, tick float64) float64 {
	if tick <= 0 {
		return px
	}
	return math.Floor(px/tick) * tick
}

// ---------- DisabledBroker（实盘未启用时的空通道：只拒单，不撮合） ----------

type DisabledBroker struct{}

func (b *DisabledBroker) Mode() string { return "off" }

func (b *DisabledBroker) BalanceUSDT(ctx context.Context) (float64, error) { return 0, nil }

func (b *DisabledBroker) PlaceTPSL(ctx context.Context, pos model.Position) error { return nil }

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

// MarketOrder 按数量提交市价单，解析 executedQty 与均价（缺均价时以 cumQuote 换算）；零成交视为失败。
func (b *BinanceBroker) MarketOrder(ctx context.Context, symbol, side string, qty, refPrice float64) (float64, float64, error) {
	if !b.enabled {
		return 0, 0, fmt.Errorf("live trading disabled")
	}
	p := url.Values{}
	p.Set("symbol", symbol)
	p.Set("side", side)
	p.Set("type", "MARKET")
	p.Set("quantity", qtyStr(qty))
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
	slog.Info("live order filled", "symbol", symbol, "side", side, "qty", fq, "price", px, "orderId", r.OrderID)
	return px, fq, nil
}

// PlaceTPSL 挂交易所侧止盈止损：现货/杠杆 OCO（同一数量兼挂止盈限价与止损触发）、
// 合约两张 reduceOnly 条件单。挂单失败只记日志，本地 TP/SL 监控始终兜底。
func (b *BinanceBroker) PlaceTPSL(ctx context.Context, pos model.Position) error {
	if !b.enabled {
		return nil
	}
	qty := qtyStr(pos.Qty)
	if b.cfg.Market.Universe == "spot" || b.cfg.Market.Universe == "margin" {
		// 现货多头 OCO：同一数量同时挂止盈限价与止损触发。
		p := url.Values{}
		p.Set("symbol", pos.Symbol)
		p.Set("side", "SELL")
		p.Set("quantity", qty)
		p.Set("price", strconv.FormatFloat(pos.TPPrice, 'f', -1, 64))
		p.Set("stopPrice", strconv.FormatFloat(pos.SLPrice, 'f', -1, 64))
		p.Set("stopLimitPrice", strconv.FormatFloat(pos.SLPrice*0.99, 'f', -1, 64))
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
