package config

import "fmt"

const (
	BookRealtime = "realtime"
	BookBalanced = "balanced"
	BookEconomy  = "economy"
)

// BookSubscriptions 只控制 U 本位非必要的买卖一，不能用来关闭策略或风控的数据源。
type BookSubscriptions struct {
	Mode            string `json:"mode"`
	IntervalSec     int    `json:"intervalSec"`
	FollowSelection bool   `json:"followSelection"`
}

func DefaultBookSubscriptions() BookSubscriptions {
	return BookSubscriptions{Mode: BookRealtime, IntervalSec: 5, FollowSelection: true}
}

func (s BookSubscriptions) Validate() error {
	switch s.Mode {
	case BookRealtime, BookBalanced, BookEconomy:
	default:
		return fmt.Errorf("行情订阅模式无效")
	}
	if s.IntervalSec != 5 && s.IntervalSec != 10 && s.IntervalSec != 30 {
		return fmt.Errorf("盘口快照间隔仅支持 5、10 或 30 秒")
	}
	return nil
}
