package market

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"binance-trader/internal/model"
)

// 同一合约的状态和成交量共用 Series 锁。每次失联都换一个 gap 指针，
// 旧连接的 HTTP 回包即使晚于下一次订阅确认也不能结束新缺口。
type optionGap struct {
	since, next time.Time
	afterID     int64
	requiredID  int64 // 已发现但超过实时接收时限的成交，REST 至少要覆盖到这里
	attempts    int
	fetching    bool
	live        time.Time
	bridge      optionFill // 本次连接连续收到的最新一段逐笔的起点
}

func (v *optionVolumes) pause(now time.Time) {
	v.managed = true
	g := &optionGap{since: now.Add(-longWindowThreshold), afterID: v.highID, next: now}
	if old := v.gap; old != nil {
		g.since, g.afterID, g.live = old.since, old.afterID, old.live
		g.requiredID = old.requiredID
	} else {
		// 断线检测可能迟于实际中断。保留已确认的一端，不能从检测时间起算。
		for _, t := range []time.Time{v.latest, v.verified} {
			if start := t.Add(-15 * time.Second); start.After(g.since) {
				g.since = start
			}
		}
	}
	v.gap = g
}

// 单笔迟到后可能长期没有下一笔。拒绝将它当作实时成交，同时立即核对历史。
func (v *optionVolumes) delayed(t OptionTrade, now time.Time) {
	if !v.managed || t.ID <= v.highID || now.Sub(t.TS) > longWindowThreshold {
		return
	}
	if v.gap == nil {
		v.pause(now)
	}
	g := v.gap
	if t.TS.Before(g.since) {
		if g.fetching {
			// 在途请求按原起点判断是否需要分钟回补，不能用它确认扩大后的范围。
			extended := *g
			extended.fetching, extended.next = false, now
			v.gap = &extended
			g = v.gap
		}
		g.since = t.TS
	}
	g.requiredID = max(g.requiredID, t.ID)
}

func (v *optionVolumes) status(now time.Time, baselineMin int) string {
	if v.gap != nil {
		if v.gap.attempts > 0 {
			return "incomplete"
		}
		return "syncing"
	}
	if !v.managed {
		return ""
	}
	// 完整分钟总量可以用作分母。若滚动边界切到只剩总量的分钟内，
	// 无法确定其中有多少成交在窗口内，等窗口滑过再恢复。
	if baselineMin <= 0 {
		baselineMin = 60
	}
	now = v.windowTime(now)
	for _, minutes := range [...]int{1, min(70, baselineMin)} {
		ms := now.Add(-time.Duration(minutes) * time.Minute).UnixMilli()
		start := ms / minuteMS * minuteMS
		if start <= 0 {
			continue
		}
		b := &v.minutes[(start/minuteMS)%int64(len(v.minutes))]
		if b.start == start && b.partial && start != ms {
			return "partial"
		}
	}
	return ""
}

type optionJob struct {
	symbol  string
	series  *Series
	gap     *optionGap
	since   time.Time
	start   time.Time
	bridge  optionFill
	through int64 // 发出请求前已通过实时流连续性检查的最后一笔
}

type optionPatch struct {
	trades []OptionTrade
	bars   []model.Candle
}

func (f *BinanceFeed) fetchOptionPatch(ctx context.Context, job optionJob) (optionPatch, error) {
	rows, err := f.OptionTradeHistory(ctx, job.symbol, job.since, job.gap.afterID)
	if !errors.Is(err, ErrOptionHistoryTruncated) {
		return optionPatch{trades: rows}, err
	}
	// 期权最近成交不支持按 tradeId 翻页。页首可能只覆盖同一毫秒的部分成交，
	// 这一分钟也必须用已收盘 K 线核对，不能分摊或虚构逐笔。
	first := job.since.Truncate(time.Minute)
	last := rows[0].TS.Truncate(time.Minute)
	// 高频合约的最近页可能始终只覆盖当前分钟。只需补到订阅后
	// 连续收到的第一笔，再在提交时核实这段 WS 成交与 REST 页首相接。
	if job.bridge.id > 0 && job.bridge.id < rows[0].ID {
		last = time.UnixMilli(job.bridge.ms).Truncate(time.Minute)
		if last.Before(first) {
			return optionPatch{trades: rows}, nil
		}
	}
	end := last.Add(time.Minute)
	if end.After(job.start) {
		return optionPatch{}, errors.New("期权成交缺口仍在未收盘分钟内")
	}
	n := int(end.Sub(first) / time.Minute)
	bars, err := f.klines(ctx, job.symbol, "1m", n, end.UnixMilli()-1, false)
	if err != nil {
		return optionPatch{}, err
	}
	if len(bars) != n {
		return optionPatch{}, errors.New("期权成交缺口的闭合分钟不完整")
	}
	for i, c := range bars {
		if c.TS != first.Unix()+int64(i)*60 {
			return optionPatch{}, errors.New("期权回补分钟不连续")
		}
	}
	return optionPatch{trades: rows, bars: bars}, nil
}

func (v *optionVolumes) covers(first, last int64) bool {
	if last-first >= int64(len(v.seen)) {
		return false
	}
	for id := last; id >= first; id-- {
		if _, ok := v.seen[id]; !ok {
			return false
		}
	}
	return true
}

// 先核对右边界和所有重叠成交，再提交整页。网络请求期间 WS 一直写同一份去重表。
func (v *optionVolumes) merge(job optionJob, p optionPatch) error {
	end := job.gap.afterID
	cut := job.start.Add(-longWindowThreshold)
	added := make(map[int64]float64)
	for _, t := range p.trades {
		end = t.ID
		ms := t.TS.UnixMilli()
		// REST 页内已按时间检查。两端恰好不重叠时，也要核对相邻的实时编号。
		if prev, ok := v.seen[t.ID-1]; ok && prev.ms > ms {
			return fmt.Errorf("期权成交 %d 早于前一笔实时成交", t.ID)
		}
		if next, ok := v.seen[t.ID+1]; ok && next.ms < ms {
			return fmt.Errorf("期权成交 %d 晚于后一笔实时成交", t.ID)
		}
		if known, ok := v.seen[t.ID]; ok {
			if known.ms != ms || known.qty != t.Qty {
				return fmt.Errorf("期权成交 %d 与实时记录冲突", t.ID)
			}
			continue
		}
		if t.TS.Before(cut) {
			continue
		}
		minute := ms / minuteMS
		added[minute] += t.Qty
		b := &v.minutes[minute%int64(len(v.minutes))]
		if math.IsInf(added[minute], 0) || b.start == minute*minuteMS && math.IsInf(b.sum+added[minute], 0) {
			return errors.New("期权逐笔成交量溢出")
		}
	}
	if end < job.gap.requiredID {
		return errors.New("期权最近成交尚未覆盖已知的迟到成交")
	}
	// REST 可能暂时落后于 WS。只有页尾至当前最新 ID 之间的每笔均已收到才算衔接。
	if end < v.highID && !v.covers(end+1, v.highID) {
		return errors.New("期权最近成交尚未接上实时流")
	}
	if len(p.trades) > 0 && job.bridge.id > 0 && job.bridge.id < p.trades[0].ID {
		// 跳号时会重置 bridge，因此请求前这一段已连续。只查请求期间
		// 新到的成交，避免长时间 REST 故障后反复查找已滑出缓存的旧 ID。
		last := p.trades[0].ID - 1
		if last > job.through && !v.covers(max(job.bridge.id, job.through+1), last) {
			return errors.New("期权实时流存在尚未回补的成交")
		}
	}
	for _, c := range p.bars {
		minute := c.TS / 60
		b := &v.minutes[minute%int64(len(v.minutes))]
		sum := added[minute]
		if b.start == c.TS*1000 {
			sum += b.sum
		}
		if sum-c.Vol > 1e-10*math.Max(c.Vol, sum) {
			return errors.New("期权回补分钟成交量小于已收到的逐笔量")
		}
	}
	for _, t := range p.trades {
		if !t.TS.Before(cut) {
			v.add(t)
		}
	}
	for _, c := range p.bars {
		b := v.bucket(c.TS * 1000)
		if b == nil {
			continue // 等待响应期间已滑出 70 分钟缓存
		}
		b.setTotal(c.Vol)
		v.noteStart(time.Unix(c.TS, 0))
	}
	// 稀疏合约最近一笔可能早于滚动缓存。仍保留编号供下一次跳号检查。
	if len(p.trades) > 0 {
		v.noteStart(p.trades[0].TS)
	}
	v.highID = max(v.highID, end)
	v.verified = job.start
	return nil
}

// completeOptionJob 只重算当前一次，不将整页成交重放进价格、策略或事件通道。
func (e *Engine) completeOptionJob(job optionJob, p optionPatch, err error, now time.Time) error {
	e.mu.RLock()
	s, cfg, meta := e.series[job.symbol], e.radar, e.metas[job.symbol]
	e.mu.RUnlock()
	if s == nil || s != job.series {
		return nil
	}
	s.mu.Lock()
	v := s.options
	if s.radar.retired || v == nil || v.gap != job.gap {
		s.mu.Unlock()
		return nil
	}
	if err == nil {
		err = v.merge(job, p)
	}
	if err != nil {
		g := v.gap
		g.fetching = false
		g.next = now.Add(time.Second << min(g.attempts, 6))
		g.attempts++
		s.mu.Unlock()
		return err
	}
	v.gap = nil
	// 恢复前已命中或只有历史成交时，当前条件只同步标记，不追发历史告警。
	end := v.windowTime(now)
	v.quiet = job.gap.live.UnixMilli() < end.Add(-time.Minute).UnixMilli() && v.since(end, time.Minute) > 0
	event := s.optionEventLocked(now, meta, cfg.rules)
	s.mu.Unlock()
	cfg.emit(event)
	return nil
}
