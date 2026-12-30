package market

import (
	"maps"
	"slices"
	"time"
)

// 出池时只保留各规则的最近记录时间，不能把旧行情或活动状态带入新序列。
// 最大可配冷却为 24 小时。另设容量上限，防止频繁更换标的撑大缓存。
const maxRadarCooldowns = 16_384

type radarKey struct {
	universe, symbol string
}

type radarCooldown struct {
	removed  time.Time
	recorded [ruleCount]time.Time
}

func (e *Engine) retireRadarLocked(symbol string, now time.Time) {
	if e.radar.rules == nil {
		return
	}
	s := e.series[symbol]
	s.mu.Lock()
	s.radar.retired = true
	s.radar.active = radarFlags{}
	recorded := s.radar.recorded
	s.mu.Unlock()
	if recorded == ([ruleCount]time.Time{}) {
		return
	}
	if e.radarHistory == nil {
		e.radarHistory = make(map[radarKey]radarCooldown)
	}
	e.radarHistory[radarKey{e.radar.rules.universe, symbol}] = radarCooldown{removed: now, recorded: recorded}
}

func (e *Engine) newRadarSeriesLocked(symbol string, now time.Time) *Series {
	s := NewSeries()
	if r := e.radar.rules; r != nil {
		s.radar.rules = r
		if r.universe == "options" {
			s.options = e.newOptionVolumesLocked(now)
		}
		key := radarKey{r.universe, symbol}
		if prev, ok := e.radarHistory[key]; ok {
			if now.Sub(prev.removed) < 24*time.Hour {
				s.radar.recorded = prev.recorded
			}
			delete(e.radarHistory, key)
		}
	}
	return s
}

func (e *Engine) pruneRadarHistoryLocked(now time.Time) {
	for key, prev := range e.radarHistory {
		if now.Sub(prev.removed) >= 24*time.Hour {
			delete(e.radarHistory, key)
		}
	}
	if excess := len(e.radarHistory) - maxRadarCooldowns; excess > 0 {
		keys := slices.Collect(maps.Keys(e.radarHistory))
		slices.SortFunc(keys, func(a, b radarKey) int {
			return e.radarHistory[a].removed.Compare(e.radarHistory[b].removed)
		})
		for _, key := range keys[:excess] {
			delete(e.radarHistory, key)
		}
	}
}
