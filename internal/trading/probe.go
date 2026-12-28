package trading

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"binance-trader/internal/config"
)

// Probe checks the authenticated read endpoint for the selected market. It
// does not submit a test order or change any exchange or local account state.
func Probe(ctx context.Context, c config.Config, key, secret string) (string, error) {
	return ProbeIdentity(ctx, c, key, secret, nil)
}

// ProbeIdentity also checks whether this credential belongs to another
// ledger. The callback is read-only, so testing cannot claim an account.
func ProbeIdentity(ctx context.Context, c config.Config, key, secret string, check func(int64) error) (string, error) {
	x, err := exchangeWithKeys(c, key, secret)
	if err != nil {
		return "", err
	}
	if x.mode == Paper {
		return "本地模拟无需交易所密钥", nil
	}
	defer x.private.CloseIdleConnections()
	return x.probeWithIdentity(ctx, c.Market.Universe, check)
}

// RequireIdentity is installed once by the account manager, before
// publishing the immutable credentials or starting any workers.
func (d *Desk) RequireIdentity(bind func(int64) error) {
	d.bindIdentity = bind
	d.identityIssue = "正在核验币安账户身份"
}

func (d *Desk) identityPending() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.identityIssue != ""
}

func (x *exchange) checkIdentity(ctx context.Context, check func(int64) error) error {
	var account struct {
		UID int64 `json:"uid"`
	}
	if err := x.get(ctx, "spot", "/api/v3/account", nil, &account); err != nil {
		return errUIDUnavailable
	}
	return verifyUID(ctx, account.UID, check)
}

var errUIDUnavailable = errors.New("无法核验币安账户 UID，请检查现货账户读取权限、密钥和网络")

func verifyUID(ctx context.Context, uid int64, check func(int64) error) error {
	if uid <= 0 {
		return errUIDUnavailable
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return check(uid)
}

func (d *Desk) verifyIdentity(ctx context.Context) {
	for ctx.Err() == nil {
		err := d.x.checkIdentity(ctx, d.bindIdentity)
		if ctx.Err() != nil {
			return
		}
		d.mu.Lock()
		if err == nil {
			d.identityIssue = ""
		} else {
			d.identityIssue = err.Error()
		}
		d.mu.Unlock()
		if err == nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
}

func (x *exchange) probe(ctx context.Context, market string) (string, error) {
	return x.probeWithIdentity(ctx, market, nil)
}

func (x *exchange) probeWithIdentity(ctx context.Context, market string, check func(int64) error) (string, error) {
	if check != nil && market != "spot" {
		if err := x.checkIdentity(ctx, check); err != nil {
			return "", err
		}
	}
	if x.usesPM(market) {
		pm, err := x.readPM(ctx)
		if err != nil || pm.Status != "NORMAL" {
			return "", errors.New("组合保证金账户不可用，请检查授权和账户状态")
		}
		return "组合保证金账户读取成功", nil
	}
	var raw struct {
		UID                                    int64
		CanTrade                               *bool
		TradeEnabled                           *bool
		Balances, Positions, UserAssets, Asset []json.RawMessage
	}
	path := map[string]string{"spot": "/api/v3/account", "futures": "/fapi/v3/account", "coinm": "/dapi/v1/account", "margin": "/sapi/v1/margin/account", "options": "/eapi/v1/marginAccount"}[market]
	if path == "" {
		return "", errors.New("当前市场不支持账户测试")
	}
	if err := x.get(ctx, market, path, nil, &raw); err != nil {
		return "", errors.New("账户读取失败，请核对当前市场、密钥、IP 授权及网络")
	}
	if check != nil && market == "spot" {
		if err := verifyUID(ctx, raw.UID, check); err != nil {
			return "", err
		}
	}
	if market == "spot" && raw.Balances == nil || (market == "futures" || market == "coinm") && raw.Positions == nil ||
		market == "options" && raw.Asset == nil || market == "margin" && raw.UserAssets == nil {
		return "", errors.New("未收到有效的账户信息")
	}
	if raw.CanTrade != nil && !*raw.CanTrade || raw.TradeEnabled != nil && !*raw.TradeEnabled {
		return "", errors.New("账户读取成功，但此市场交易受限")
	}
	return "当前市场账户读取成功，未验证下单权限", nil
}

// SwitchReady is checked before and after draining the two background workers.
// A storage fault may leave the in-memory exposure newer than the durable one.
func (d *Desk) SwitchReady() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.s.Open)+len(d.s.Pending)+len(d.busy)+d.closingAll > 0 || d.s.Locks["storage"] != "" {
		return errors.New("当前账户有持仓、未决委托或存储异常，请先核对")
	}
	for _, q := range d.s.Quotes {
		if q.Status == "UNKNOWN" || q.Status == "PROCESS" {
			return errors.New("闪兑尚未核账")
		}
	}
	if d.s.P2P != nil && (d.s.P2P.Unknown != "" || d.s.P2P.active() != nil) {
		return errors.New("P2P 尚有未完成操作")
	}
	return nil
}
