package trading

import (
	"crypto/sha256"
	"fmt"
	"time"

	"binance-trader/internal/model"
)

// A poll or a restart can observe the same quote or request status again.
// Keep its identity stable without including private IDs in the activity.
func (d *Desk) tradeStatus(id string, a model.Activity) model.Activity {
	a.Key = fmt.Sprintf("%x/%s", sha256.Sum256([]byte(id)), a.Status)
	a.Mode, a.TS = d.x.mode, time.Now()
	return a
}

// Store the receipt with its existing audit. The callback follows that
// audit and must keep the subscriptions selected for the receipt.
func (d *Desk) recordTradeActivity(ev model.AuditEvent, a model.Activity, prior ...model.Activity) {
	a.Original = &model.ActivityPublication{CaptureFirst: true}
	facts := append(prior, a)
	ev.JournalActivities = &facts
	d.RecordAudit(ev)
	d.emit("activity", a)
}

func (d *Desk) recordQuoteActivity(ev model.AuditEvent, q Quote) {
	a := model.Activity{Kind: "trade.convert", Universe: "convert", Status: q.Status, Symbol: q.From + "/" + q.To, Qty: q.Amount}
	if q.Status == "UNKNOWN" {
		a.Reason = "请核对闪兑结果，勿重复提交"
	}
	d.recordTradeActivity(ev, d.tradeStatus(q.ID, a))
}

func (d *Desk) paperP2PActivity(o P2POrder) model.Activity {
	return d.tradeStatus(o.ID, model.Activity{Kind: "trade.p2p", Universe: "p2p", Status: o.Status,
		Symbol: o.Asset + "/" + o.Fiat, Side: o.Side, Qty: o.Amount, Price: o.Price})
}

// A new paper request can also expire the previous escrow. The two
// notifications share the existing audit when that request succeeds.
func (d *Desk) emitPaperP2P(o P2POrder) []model.Activity {
	if o.ID == "" {
		return nil
	}
	a := d.paperP2PActivity(o)
	a.Original = new(model.ActivityPublication)
	d.emit("activity", a)
	return []model.Activity{a}
}

// Only use validated command fields or the matching account-owned ad.
// Never copy payment details, ad IDs, free text or counterparties.
func adActivity(ad P2PAd) model.Activity {
	a := model.Activity{Kind: "trade.p2p", Universe: "p2p"}
	if assetPattern.MatchString(ad.Asset) && assetPattern.MatchString(ad.Fiat) {
		a.Symbol = ad.Asset + "/" + ad.Fiat
	}
	if ad.Side == "BUY" || ad.Side == "SELL" {
		a.Side = ad.Side
	}
	if valid(ad.Price) && valid(ad.Available) {
		a.Price, a.Qty = ad.Price, ad.Available
	}
	return a
}
