package market

// adapter 单个市场的端点与流约定（纯数据，无 IO）。按 market.universe 选择；
// margin（杠杆现货）行情与现货同源，仅池过滤多一层 MARGIN 权限要求。
// 期货走 combined @miniTicker（实测 2s 一推、带累计成交量但无买卖一价，价差在期货模式不可用；
// 流量约为全量 @ticker 一半、远低于实时 bookTicker），不再订实时 bookTicker；
// 期权保留 bookmid（盘口中间价派生）。
type adapter struct {
	exchangeInfoPath string
	tickerPath       string // 常规市场 24h ticker；期权为 /eapi/v1/ticker（结构不同，专用解析）
	klinesPath       string
	pricePath        string // 断流补数；期权复用 tickerPath
	tickerStream     string // arr 模式的全市场流名（combined/bookmid 不用）
	tickerMode       string // arr=全市场流 combined=逐币种组合订阅 bookmid=盘口中间价派生
	quoteAssets      map[string]bool
	wsPrefix         string // WS 路径前缀：期货新端点 /market（旧 /stream 在 fstream 已不再推送），其余市场空（legacy 路径）
	tickerSuffix     string // 组合订阅的 ticker 流后缀（@ticker/@miniTicker），空缺省 @ticker
}

func adapterFor(u string) adapter {
	switch u {
	case "futures":
		return adapter{"/fapi/v1/exchangeInfo", "/fapi/v1/ticker/24hr", "/fapi/v1/klines", "/fapi/v1/ticker/price", "", "combined", map[string]bool{"USDT": true}, "/market", "@miniTicker"}
	case "coinm":
		return adapter{"/dapi/v1/exchangeInfo", "/dapi/v1/ticker/24hr", "/dapi/v1/klines", "/dapi/v1/ticker/price", "!ticker@arr", "arr", map[string]bool{"USD": true}, "", "@ticker"}
	case "options":
		return adapter{"/eapi/v1/exchangeInfo", "/eapi/v1/ticker", "/eapi/v1/klines", "/eapi/v1/ticker", "", "bookmid", map[string]bool{"USDT": true}, "", "@ticker"}
	default: // spot, margin
		return adapter{"/api/v3/exchangeInfo", "/api/v3/ticker/24hr", "/api/v3/klines", "/api/v3/ticker/price", "", "combined", map[string]bool{"USDT": true}, "", "@ticker"}
	}
}

func (f *BinanceFeed) adapter() adapter {
	return adapterFor(f.getCfg().Market.Universe)
}
