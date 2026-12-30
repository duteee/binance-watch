// Backfill reads the local terminal's public chart data and the active account's
// closed trades. It does not open the trading database or send trading commands.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/review"
)

func main() {
	port := flag.Int("port", 8080, "本机终端端口")
	dir := flag.String("data", "data", "本地复盘行情目录")
	flag.Parse()
	client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path string, dst any) error {
		resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/%s", *port, path))
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("行情或台账读取失败 %d", resp.StatusCode)
		}
		return json.NewDecoder(resp.Body).Decode(dst)
	}
	var trades []model.TradeRecord
	if err := get("trades?limit=1000", &trades); err != nil {
		log.Fatal(err)
	}
	cache, err := review.Load(*dir)
	if err != nil {
		log.Fatal(err)
	}
	added, failed := 0, 0
	for _, t := range trades {
		cache.Apply(&t)
		if t.ExcursionSource == "endpoints" {
			ok, err := cache.Collect(t, func(limit int, end int64) ([]model.Candle, error) {
				path := fmt.Sprintf("symbols/%s/klines?universe=%s&interval=1m&limit=%d&endTime=%d", url.PathEscape(t.Symbol), url.QueryEscape(t.Universe), limit, end)
				var bars []model.Candle
				err := get(path, &bars)
				return bars, err
			})
			if err != nil {
				failed++
				log.Printf("%s %s: %v", t.Universe, t.Symbol, err)
			}
			if ok {
				added++
				cache.Apply(&t)
			}
		}
		if t.ExcursionSource == "klines" || t.ExcursionSource == "endpoints" {
			fmt.Printf("%s %s %s MFE %+.4f%% MAE %+.4f%% %s\n", t.ExitTS.Format(time.RFC3339), t.Symbol, t.Side, t.MfePct, t.MaePct, t.ExcursionSource)
		}
	}
	if added > 0 {
		if err := cache.Save(*dir); err != nil {
			log.Fatal(err)
		}
	}
	fmt.Printf("检查 %d 笔，新增 %d 个历史区间，失败 %d 个\n", len(trades), added, failed)
	if failed > 0 {
		log.Fatal("未完成区间仅保留开平价估计，可在对应市场重试")
	}
}
