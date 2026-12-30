package market

import (
	"fmt"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func optionRecoveryCandle(start time.Time, qty string) string {
	return fmt.Sprintf(`[%d,"100","100","100","100",%q,%d,"400",8,"0","0","0"]`,
		start.UnixMilli(), qty, start.Add(time.Minute).UnixMilli()-1)
}

func TestFetchOptionPatchWaitsForTruncatedMinuteToClose(t *testing.T) {
	first := time.Unix(1700000000, 0).Truncate(time.Minute)
	second, end := first.Add(time.Minute), first.Add(2*time.Minute)
	// 秒级截断从第一分钟的中段开始，最近成交页只能回溯到第二分钟。
	job := optionJob{symbol: optionHistorySymbol, gap: &optionGap{afterID: 10}, since: first.Add(15 * time.Second)}
	var candles atomic.Int32
	f := optionHistoryFeed(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("symbol") != job.symbol {
			t.Errorf("wrong symbol in %s", r.URL)
		}
		switch r.URL.Path {
		case "/eapi/v1/trades":
			fmt.Fprintf(w, "[%s,%s]", optionHistoryRow(15, second.Add(3*time.Second).UnixMilli()),
				optionHistoryRow(16, second.Add(4*time.Second).UnixMilli()))
		case "/eapi/v1/klines":
			candles.Add(1)
			if q.Get("interval") != "1m" || q.Get("limit") != "2" || q.Get("endTime") != strconv.FormatInt(end.UnixMilli()-1, 10) {
				t.Errorf("must request exactly two closed minutes: %s", r.URL)
			}
			fmt.Fprintf(w, "[%s,%s]", optionRecoveryCandle(first, "1.5"), optionRecoveryCandle(second, "2.5"))
		default:
			t.Errorf("unexpected history request %s", r.URL)
			http.NotFound(w, r)
		}
	})
	for _, now := range []time.Time{second.Add(10 * time.Second), end.Add(-time.Millisecond)} {
		job.start = now
		p, err := f.fetchOptionPatch(t.Context(), job)
		if err == nil || len(p.bars)+len(p.trades) != 0 || candles.Load() != 0 {
			t.Fatalf("used open candle or returned incomplete patch at %v: %+v, %v", now, p, err)
		}
	}
	job.start = end
	p, err := f.fetchOptionPatch(t.Context(), job)
	if err != nil || candles.Load() != 1 || len(p.trades) != 2 || p.trades[0].ID != 15 || p.trades[1].ID != 16 ||
		len(p.bars) != 2 || p.bars[0].TS != first.Unix() || p.bars[1].TS != second.Unix() ||
		p.bars[0].Vol != 1.5 || p.bars[1].Vol != 2.5 {
		t.Fatalf("missing overlap trades or wrong closed candle range: %+v, %v", p, err)
	}
}

func TestFetchOptionPatchRejectsIncompleteClosedMinutes(t *testing.T) {
	first := time.Unix(1700000000, 0).Truncate(time.Minute)
	second, end := first.Add(time.Minute), first.Add(2*time.Minute)
	job := optionJob{symbol: optionHistorySymbol, gap: &optionGap{afterID: 10}, since: first, start: end}
	one := optionRecoveryCandle(first, "1")
	for name, rows := range map[string]string{
		"short page":       one,
		"skipped minute":   one + "," + optionRecoveryCandle(end, "1"),
		"duplicate minute": one + "," + one,
		"invalid quantity": one + "," + optionRecoveryCandle(second, "NaN"),
	} {
		t.Run(name, func(t *testing.T) {
			f := optionHistoryFeed(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/eapi/v1/trades":
					fmt.Fprintf(w, "[%s]", optionHistoryRow(15, second.UnixMilli()))
				case "/eapi/v1/klines":
					fmt.Fprintf(w, "[%s]", rows)
				default:
					t.Errorf("unexpected history request %s", r.URL)
					http.NotFound(w, r)
				}
			})
			p, err := f.fetchOptionPatch(t.Context(), job)
			if err == nil || len(p.trades)+len(p.bars) != 0 {
				t.Fatalf("accepted invalid partial patch: %+v, %v", p, err)
			}
		})
	}
}

// 成交密集到最近页始终落在未收盘分钟内时，已连续收到的 WS 前缀可缩短缺口。
func TestFetchOptionPatchUsesVerifiedLiveBridge(t *testing.T) {
	base := time.Unix(1700000000, 0).Truncate(time.Minute)
	now := base.Add(2*time.Minute + 10*time.Second)
	v := &optionVolumes{}
	v.add(recoveryTrade(10, base, 1))
	v.pause(now)
	v.add(recoveryTrade(13, base.Add(20*time.Second), 1))
	job := optionJob{symbol: optionHistorySymbol, gap: v.gap, start: now, since: base, bridge: v.seen[13]}
	f := optionHistoryFeed(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/eapi/v1/trades":
			fmt.Fprintf(w, "[%s]", optionHistoryRow(15, now.UnixMilli()))
		case "/eapi/v1/klines":
			if q := r.URL.Query(); q.Get("limit") != "1" || q.Get("endTime") != strconv.FormatInt(base.Add(time.Minute).UnixMilli()-1, 10) {
				t.Errorf("should only fetch the first minute, got %s", r.URL)
			}
			fmt.Fprintf(w, "[%s]", optionRecoveryCandle(base, "4"))
		default:
			http.NotFound(w, r)
		}
	})
	p, err := f.fetchOptionPatch(t.Context(), job)
	if err != nil {
		t.Fatal(err)
	}
	if v.merge(job, p) == nil || v.highID != 13 {
		t.Fatal("trade 14 still missing, cannot use bridge")
	}
	v.add(recoveryTrade(14, now.Add(-time.Second), 2))
	if err := v.merge(job, p); err != nil {
		t.Fatal(err)
	}
	v.gap = nil
	if v.status(now, 10) != "" || v.since(now, 10*time.Minute) != 6.1 || v.since(now, time.Minute) != 2.1 {
		t.Fatal("closed volume and live stream joined incorrectly")
	}
}
