package trading

import (
	"errors"

	"binance-trader/internal/config"
)

func signedPermissions(c config.Config) config.Permissions {
	p := c.AccountPermissions(c.AccountID)
	if !p.Controlled {
		return config.Permissions{}
	}
	p.P2PAgent = c.Execution.Mode == Live && p.P2PAgent
	p.P2PMerchant = p.P2PAgent && p.P2PMerchant
	return p
}

// Bind the desk to its own account, including when another desk is selected.
// Only callers without a runtime source keep the original startup snapshot.
func deskPermissions(c config.Config) func() config.Permissions {
	if c.Execution.Mode == Paper {
		return func() config.Permissions {
			return config.Permissions{AutoTrade: true, Borrow: true, OptionShort: true, Leverage: true}
		}
	}
	if c.Permissions == nil {
		p := signedPermissions(c)
		return func() config.Permissions { return p }
	}
	return func() config.Permissions { return signedPermissions(c) }
}

// Closing a borrowed position may require AUTO_REPAY even after permission to
// borrow is withdrawn. None of the entry switches apply to such exits.
func (d *Desk) entryPermission(t Ticket, strategy bool) error {
	if t.Action != "OPEN" {
		return nil
	}
	p := d.permissions()
	switch {
	case d.x.mode != Paper && !p.Controlled:
		return errors.New("尚未设置控制口令，禁止开仓")
	case strategy && !p.AutoTrade:
		return errors.New("策略自动开仓授权已关闭，取消开仓委托")
	case t.Borrow && !p.Borrow:
		return errors.New("未授权自动借币")
	case t.Universe == "options" && t.Side == "SHORT" && !p.OptionShort:
		return errors.New("期权卖方开仓未授权")
	}
	return nil
}
