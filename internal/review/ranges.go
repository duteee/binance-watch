// Package review projects historical market observations onto closed trades.
// No recovery snapshot, fill, notification or original journal entry is rewritten.
package review

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	"binance-trader/internal/model"
)

const cacheFile = "review-ranges.json"

// Ranges only stores public prices, keyed by market, instrument and complete
// minutes held. Entry/exit fills and direction always come from the caller.
type Ranges map[string]struct{ High, Low float64 }

func window(t model.TradeRecord) (key string, start, end int64) {
	if (t.Mode != "paper" && t.Mode != "live") || t.Universe == "" || t.Symbol == "" || t.EntryTS.IsZero() || t.ExitTS.IsZero() {
		return "", 0, 0
	}
	start = t.EntryTS.Add(time.Minute - time.Nanosecond).Truncate(time.Minute).Unix()
	end = t.ExitTS.Truncate(time.Minute).Unix()
	if start >= end {
		return "", 0, 0
	}
	return fmt.Sprintf("%s/%s/%d/%d", t.Universe, t.Symbol, start, end), start, end
}

func (r Ranges) Apply(t *model.TradeRecord) {
	// A true measured zero and legacy non-zero observations must survive.
	if t.ExcursionSource != "" && t.ExcursionSource != "endpoints" || t.ExcursionSource == "" && (t.MfePct != 0 || t.MaePct != 0) {
		return
	}
	key, _, _ := window(*t)
	p := r[key]
	t.SetExcursions(p.High, p.Low)
	if t.ExcursionSource == "tracked" {
		t.ExcursionSource = "klines"
	}
}

// Collect is offline maintenance. Never fetch candles from a journal read or while holding a trading lock.
func (r Ranges) Collect(t model.TradeRecord, fetch func(limit int, endMS int64) ([]model.Candle, error)) (bool, error) {
	key, start, end := window(t)
	if key == "" {
		return false, nil
	}
	if _, exists := r[key]; exists {
		return false, nil
	}
	high, low := 0.0, math.Inf(1)
	for end > start {
		n := min(1000, int((end-start)/60))
		bars, err := fetch(n, end*1000-1)
		if err != nil {
			return false, err
		}
		if len(bars) != n {
			return false, fmt.Errorf("缺少分钟行情，需要 %d 根，收到 %d 根", n, len(bars))
		}
		end -= int64(n) * 60
		for i, c := range bars {
			if c.TS != end+int64(i)*60 || !(c.Low > 0 && c.High >= c.Low) || math.IsInf(c.High, 0) {
				return false, errors.New("分钟时间不连续或高低价无效")
			}
			high, low = max(high, c.High), min(low, c.Low)
		}
	}
	r[key] = struct{ High, Low float64 }{high, low}
	return true, nil
}

func Load(dir string) (Ranges, error) {
	raw, err := os.ReadFile(filepath.Join(dir, cacheFile))
	if errors.Is(err, os.ErrNotExist) {
		return Ranges{}, nil
	}
	if err != nil {
		return nil, err
	}
	var r Ranges
	if err = json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	if r == nil {
		return nil, errors.New("复盘行情文件为空")
	}
	return r, nil
}

func (r Ranges) Save(dir string) error {
	f, err := os.CreateTemp(dir, "review-ranges-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = errors.Join(json.NewEncoder(f).Encode(r), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, cacheFile))
}
