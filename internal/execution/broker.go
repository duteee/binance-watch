package execution

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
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
	"binance-trader/internal/orderreport"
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

// IOCPrice is the limit used for both entry sizing and the wire request.
func IOCPrice(ref, tick float64, slippageBps int, buy bool) float64 {
	if !positive(ref) || !positive(tick) {
		return 0
	}
	slip := float64(slippageBps) / 10000
	if buy {
		return RoundPrice(ref*(1+slip), tick)
	}
	return snapStep(math.Ceil(ref*(1-slip)/tick-1e-9)*tick, tick)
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
	return 0, 0, fmt.Errorf("实盘未启用，请核对实盘准入及交易账户密钥")
}

// ---------- BinanceBroker（真实下单，默认禁用） ----------

type BinanceBroker struct {
	cfg     config.Config
	client  *http.Client
	apiKey  string
	secret  string
	enabled bool
	auto    bool
}

const (
	spotHost    = "api.binance.com"
	futuresHost = "fapi.binance.com"
)

func LivePrivateHosts() []string { return []string{spotHost, futuresHost} }

// NewBinanceBroker 启用条件：liveTrading=true 且环境变量中的密钥齐备。
// 密钥只从环境变量读取；任一条件不满足时 enabled=false，全部签名请求直接拒绝。
func NewBinanceBroker(cfg config.Config) *BinanceBroker {
	key := os.Getenv(cfg.Binance.APIKeyEnv)
	sec := os.Getenv(cfg.Binance.APISecretEnv)
	policy := cfg.Network()
	b := &BinanceBroker{cfg: cfg, client: &http.Client{Transport: policy.Transport(true), Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, apiKey: key, secret: sec, auto: cfg.Permissions == nil && config.LegacyPermissions().AutoTrade}
	// 安全硬约束：未显式开启 liveTrading 或缺密钥时拒绝一切真实下单。
	base := strings.TrimRight(cfg.Binance.APIBase, "/")
	official := cfg.Market.Universe == "spot" && base == "https://"+spotHost ||
		cfg.Market.Universe == "futures" && base == "https://"+futuresHost
	b.enabled = cfg.Binance.LiveTrading && key != "" && sec != "" && cfg.Execution.Mode == "live" && official &&
		(cfg.Permissions == nil || cfg.Permissions("legacy").Controlled) &&
		policy.CheckPrivate(LivePrivateHosts()...) == nil
	return b
}

func (b *BinanceBroker) entryAllowed(automatic bool) bool {
	if b.cfg.Permissions == nil {
		return !automatic || b.auto
	}
	p := b.cfg.Permissions("legacy")
	return p.Controlled && (!automatic || p.AutoTrade)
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
// 不向日志或前端传递带签名的请求 URL。
func (b *BinanceBroker) signedDo(ctx context.Context, method, path string, params url.Values) ([]byte, error) {
	if !b.enabled {
		return nil, fmt.Errorf("实盘未启用，请核对实盘准入及交易账户密钥")
	}
	params.Set("timestamp", strconv.FormatInt(time.Now().UnixMilli(), 10))
	params.Set("signature", b.sign(params))
	base := strings.TrimRight(b.cfg.Binance.APIBase, "/")
	if base == "https://data-api.binance.vision" {
		return nil, fmt.Errorf("公共行情域名不可用于账户请求")
	}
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
		return nil, fmt.Errorf("签名请求地址无效")
	}
	req.Header.Set("X-MBX-APIKEY", b.apiKey)
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("签名请求未确认 %s %s", method, path)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("交易所回报读取失败")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var detail struct {
			Code int `json:"code"`
		}
		_ = json.Unmarshal(body, &detail)
		return nil, &exchangeError{status: resp.StatusCode, code: detail.Code}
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

func newClientID() string {
	var nonce [12]byte
	rand.Read(nonce[:])
	return "bt-" + hex.EncodeToString(nonce[:])
}

// MarketOrder 按市价提交订单（兼容接口，内部委托 SmartOrder）。
func (b *BinanceBroker) MarketOrder(ctx context.Context, symbol, side string, qty, refPrice float64) (float64, float64, error) {
	return b.SmartOrder(ctx, symbol, side, qty, refPrice, 0)
}

// SmartOrder 统一实盘下单入口：携带幂等 newClientOrderId；当配置为 LIMIT_IOC 且
// MaxSlippageBps > 0 时按 refPrice±滑点上限提交 IOC 限价单防插针，否则提交 MARKET 单。
func (b *BinanceBroker) SmartOrder(ctx context.Context, symbol, side string, qty, refPrice, tickSize float64) (float64, float64, error) {
	result, err := b.Submit(ctx, model.OrderIntent{ClientID: newClientID(), Kind: "OPEN", Symbol: symbol, Side: side, Qty: qty, RefPrice: refPrice, TickSize: tickSize})
	return result.FilledPx, result.FilledQty, err
}

// Submit supports one-way linear futures and spot. Never assume an ACK is a fill.
func (b *BinanceBroker) Submit(ctx context.Context, in model.OrderIntent) (model.Order, error) {
	if !b.enabled {
		return model.Order{}, fmt.Errorf("live trading disabled")
	}
	if err := b.cfg.Execution.Validate(); err != nil {
		return model.Order{}, err
	}
	if in.OrderType != "" && in.OrderType != b.cfg.Execution.OrderType && !(in.OrderType == "MARKET" && b.cfg.Execution.OrderType == "") {
		return model.Order{}, fmt.Errorf("委托类型与通道配置不一致")
	}
	symbol, side, qty, refPrice, tickSize := in.Symbol, in.Side, in.Qty, in.RefPrice, in.TickSize
	p := url.Values{}
	p.Set("symbol", symbol)
	p.Set("side", side)
	p.Set("quantity", qtyStr(qty))
	p.Set("newClientOrderId", in.ClientID)
	if b.cfg.Market.Universe == "futures" {
		p.Set("newOrderRespType", "RESULT")
		if in.Kind != "OPEN" {
			p.Set("reduceOnly", "true")
		}
	} else {
		p.Set("newOrderRespType", "FULL")
	}
	if b.cfg.Execution.OrderType == "LIMIT_IOC" {
		if !positive(refPrice) || !positive(tickSize) {
			return model.Order{}, fmt.Errorf("IOC 缺少有效的价格参数")
		}
		limitPx := IOCPrice(refPrice, tickSize, b.cfg.Execution.MaxSlippageBps, side == "BUY")
		if in.LimitPrice != 0 && in.LimitPrice != limitPx {
			return model.Order{}, fmt.Errorf("IOC 价格与预留不一致")
		}
		if positive(limitPx) {
			in.LimitPrice = limitPx
			p.Set("type", "LIMIT")
			p.Set("timeInForce", "IOC")
			p.Set("price", strconv.FormatFloat(limitPx, 'f', -1, 64))
		} else {
			return model.Order{}, fmt.Errorf("无效 IOC 价格")
		}
	} else {
		p.Set("type", "MARKET")
	}

	path, err := b.tradeEndpoint()
	if err != nil {
		return model.Order{}, err
	}
	if in.Kind == "OPEN" && !b.entryAllowed(in.Signal.StrategyID != "") {
		return model.Order{Status: "CANCELED"}, fmt.Errorf("开仓授权已关闭，未提交委托")
	}
	body, err := b.signedDo(ctx, http.MethodPost, path, p)
	if err != nil {
		if e, ok := err.(*exchangeError); ok && orderreport.DefinitiveRejection(e.status, e.code) {
			return model.Order{}, e
		}
		return model.Order{}, fmt.Errorf("%w，等待查单", errUnknown)
	}
	return b.executionReport(ctx, body, in)
}

// PlaceTPSL 提交现货 OCO 或合约只减仓条件单，失败交由管理器冻结新仓。
func (b *BinanceBroker) PlaceTPSL(ctx context.Context, pos model.Position) error {
	return b.placeTPSL(ctx, pos, nil)
}

func (b *BinanceBroker) placeTPSL(ctx context.Context, pos model.Position, report func(string, error)) error {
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
		stopLimit := spotStopLimit(pos)
		// 现货多头 OCO：同一数量同时挂止盈限价与止损触发。
		p := url.Values{}
		p.Set("symbol", pos.Symbol)
		p.Set("side", "SELL")
		p.Set("quantity", qty)
		p.Set("listClientOrderId", pos.EntryClientID+"-oco")
		p.Set("aboveType", "LIMIT_MAKER")
		p.Set("abovePrice", qtyStr(pos.TPPrice))
		p.Set("belowType", "STOP_LOSS_LIMIT")
		p.Set("belowStopPrice", qtyStr(pos.SLPrice))
		p.Set("belowPrice", qtyStr(stopLimit))
		p.Set("belowTimeInForce", "GTC")
		raw, err := b.signedDo(ctx, http.MethodPost, "/api/v3/orderList/oco", p)
		var result struct{ ListClientOrderID, ListOrderStatus string }
		if err == nil && (json.Unmarshal(raw, &result) != nil || result.ListClientOrderID != p.Get("listClientOrderId") || result.ListOrderStatus != "EXECUTING") {
			err = errUnknown
		}
		if report != nil {
			report(p.Get("listClientOrderId"), err)
		}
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
	for idx, o := range []struct {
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
		p.Set("triggerPrice", qtyStr(o.px))
		p.Set("clientAlgoId", fmt.Sprintf("%s-%d", pos.EntryClientID, idx))
		p.Set("algoType", "CONDITIONAL")
		p.Set("reduceOnly", "true")
		raw, err := b.signedDo(ctx, http.MethodPost, "/fapi/v1/algoOrder", p)
		var result struct{ ClientAlgoID, AlgoStatus string }
		if err == nil && (json.Unmarshal(raw, &result) != nil || result.ClientAlgoID != p.Get("clientAlgoId") || result.AlgoStatus != "NEW") {
			err = errUnknown
		}
		if report != nil {
			report(p.Get("clientAlgoId"), err)
		}
		if err != nil {
			return fmt.Errorf("%s 保护单未确认: %w", o.typ, err)
		}
	}
	return nil
}

// Never cancel other strategies' or manual orders by symbol.
func (b *BinanceBroker) CancelOpenOrders(context.Context, string) error {
	return fmt.Errorf("需要按持仓关联单号撤单")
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
				return strconv.ParseFloat(bal.Free, 64)
			}
		}
		return 0, fmt.Errorf("现货余额回报未包含 USDT")
	}
	body, err := b.signedDo(ctx, http.MethodGet, "/fapi/v3/account", url.Values{})
	if err != nil {
		return 0, err
	}
	var acc struct {
		Available string `json:"availableBalance"`
	}
	if err := json.Unmarshal(body, &acc); err != nil {
		return 0, err
	}
	return strconv.ParseFloat(acc.Available, 64)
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
		if err := json.Unmarshal(body, &rows); err != nil || rows == nil {
			return nil, fmt.Errorf("合约持仓回报缺失")
		}
		var out []model.ExchangePosition
		for _, r := range rows {
			amt, err := strconv.ParseFloat(r.PositionAmt, 64)
			if err != nil || math.IsNaN(amt) || math.IsInf(amt, 0) || r.Symbol == "" {
				return nil, fmt.Errorf("合约数量或标的无效")
			}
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
		if acc.Balances == nil {
			return nil, fmt.Errorf("现货账户回报缺失")
		}
		var out []model.ExchangePosition
		for _, bal := range acc.Balances {
			if bal.Asset == "USDT" {
				continue
			}
			free, e1 := strconv.ParseFloat(bal.Free, 64)
			locked, e2 := strconv.ParseFloat(bal.Locked, 64)
			qty := addQty(free, locked)
			if e1 != nil || e2 != nil || free < 0 || locked < 0 || !positive(qty) && qty != 0 || bal.Asset == "" {
				return nil, fmt.Errorf("现货余额无效")
			}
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

// entryBook samples executable top of book for the requested symbol. It is
// independent of the scanner ticker stream, which need not carry a bid/ask.
func (b *BinanceBroker) entryBook(ctx context.Context, sym string) (bid, ask, bidQty, askQty float64, err error) {
	path := "/api/v3/ticker/bookTicker"
	if b.cfg.Market.Universe == "futures" {
		path = "/fapi/v1/ticker/bookTicker"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(b.cfg.Binance.APIBase, "/")+path+"?symbol="+url.QueryEscape(sym), nil)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	started := time.Now()
	resp, err := b.client.Do(req)
	if err != nil {
		return 0, 0, 0, 0, fmt.Errorf("盘口请求失败")
	}
	defer resp.Body.Close()
	var book struct {
		Symbol, BidPrice, AskPrice, BidQty, AskQty string
		Time                                       int64
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&book) != nil || book.Symbol != sym ||
		time.Since(started) > 2*time.Second || (book.Time > 0 && math.Abs(float64(time.Now().UnixMilli()-book.Time)) > 3000) {
		return 0, 0, 0, 0, fmt.Errorf("盘口缺失或过期")
	}
	bid = util.ParseFloat(book.BidPrice)
	ask = util.ParseFloat(book.AskPrice)
	bidQty = util.ParseFloat(book.BidQty)
	askQty = util.ParseFloat(book.AskQty)
	if !positive(bid) || !positive(ask) || bid > ask || !positive(bidQty) || !positive(askQty) {
		err = fmt.Errorf("盘口报价异常")
	}
	return
}
