package account

import (
	"bufio"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"
)

type journal struct {
	path          string
	since, cursor time.Time
	reviews       []string
	fees, funding map[string]float64
	seen          map[string]Event
	recent        []Event
}

func openJournal(path string) (journal, error) {
	j := journal{path: path, fees: map[string]float64{}, funding: map[string]float64{}, seen: map[string]Event{}}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return j, err
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		err = j.write(Event{Kind: "START", Source: "LOCAL", TS: time.Now().UTC().Add(-15 * time.Minute)})
		return j, err
	}
	if err != nil {
		return j, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64*1024)
	for {
		raw, err := r.ReadSlice('\n')
		if err == io.EOF && len(raw) == 0 {
			break
		}
		var e Event
		if err != nil || json.Unmarshal(raw, &e) != nil {
			return j, fmt.Errorf("账户流水损坏，保留原文件等待核实")
		}
		if _, err = j.accept(e, false); err != nil {
			return j, err
		}
	}
	if j.since.IsZero() {
		return j, fmt.Errorf("账户流水缺少起始时间")
	}
	return j, nil
}

func fillKey(symbol string, id int64) string { return fmt.Sprintf("trade/%s/%d", symbol, id) }

func eventKey(e Event) (string, error) {
	if e.TS.IsZero() || e.Source == "" || !validNumbers(e.Price, e.Qty, e.Amount, e.Fee, e.Realized) {
		return "", badData
	}
	switch e.Kind {
	case "FILL":
		if e.Symbol == "" || e.OrderID <= 0 || e.TradeID <= 0 || e.Price <= 0 || e.Qty <= 0 || e.Side != "BUY" && e.Side != "SELL" || e.Asset == "" && e.Fee != 0 {
			return "", badData
		}
		return fillKey(e.Symbol, e.TradeID), nil
	case "FUNDING_FEE":
		if e.TransactionID == 0 || e.Asset == "" {
			return "", badData
		}
		return fmt.Sprintf("funding/%d", e.TransactionID), nil
	case "ACCOUNT", "ORDER", "WARNING":
		if e.Kind == "WARNING" && e.Reason == "" {
			return "", badData
		}
		raw, _ := json.Marshal(e)
		return fmt.Sprintf("ws/%x", sha256.Sum256(raw)), nil
	case "REVIEW", "ACK", "START", "CURSOR":
		if e.Kind == "REVIEW" && e.Reason == "" {
			return "", badData
		}
		return "", nil
	default:
		return "", badData
	}
}

var conflict = errors.New("相同交易所编号对应的成交或费用不一致")

func (j *journal) requireReview(reason string) {
	if !slices.Contains(j.reviews, reason) {
		j.reviews = append(j.reviews, reason)
	}
}

// accept appends and fsyncs before mutating aggregates. On replay, rebuild
// from the same immutable records without touching the file.
func (j *journal) accept(e Event, persist bool) (bool, error) {
	key, err := eventKey(e)
	if err != nil {
		return false, err
	}
	if j.since.IsZero() != (e.Kind == "START") {
		return false, fmt.Errorf("账户流水起始记录不一致")
	}
	if key != "" {
		if old, seen := j.seen[key]; seen {
			if old.OrderID != e.OrderID || old.Qty != e.Qty || old.Price != e.Price || old.Side != e.Side || old.Symbol != e.Symbol ||
				old.Fee != e.Fee || old.Realized != e.Realized || old.Amount != e.Amount || old.Asset != e.Asset && (e.Kind != "FILL" || e.Fee != 0) {
				return false, conflict
			}
			return false, nil
		}
	}
	if e.Kind == "CURSOR" && (e.TS.Before(j.since) || e.TS.Before(j.cursor)) {
		return false, badData
	}
	if !validNumbers(j.fees[e.Asset]+e.Fee, j.funding[e.Asset]+e.Amount) {
		return false, badData
	}
	if persist {
		line, err := json.Marshal(e)
		if err != nil {
			return false, err
		}
		if len(line) > 60000 {
			return false, badData
		}
		flags := os.O_WRONLY | os.O_APPEND
		if e.Kind == "START" {
			flags |= os.O_CREATE | os.O_EXCL
		}
		f, err := os.OpenFile(j.path, flags, 0600)
		if err != nil {
			return false, err
		}
		if _, err = f.Write(append(line, '\n')); err == nil {
			err = f.Sync()
		}
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return false, err
		}
	}
	if key != "" {
		j.seen[key] = e
	}
	switch e.Kind {
	case "START":
		j.since = e.TS
		return true, nil
	case "CURSOR":
		j.cursor = e.TS
		return true, nil
	case "FILL":
		if e.Asset != "" {
			j.fees[e.Asset] += e.Fee
		}
		if e.External {
			j.requireReview(e.Symbol + " 成交未匹配本地委托，需人工核对")
		}
	case "FUNDING_FEE":
		j.funding[e.Asset] += e.Amount
	case "REVIEW", "WARNING":
		j.requireReview(e.Reason)
	case "ACK":
		j.reviews = nil
	}
	j.recent = append(j.recent, e)
	if len(j.recent) > 40 {
		j.recent = j.recent[1:]
	}
	return true, nil
}

func (j *journal) write(e Event) error { _, err := j.accept(e, true); return err }

func (m *Monitor) recordLocked(e Event) error {
	if m.storageErr != "" {
		return errors.New(m.storageErr)
	}
	if err := m.journal.write(e); err != nil {
		m.storageErr = "流水写入或一致性校验失败，需离线核对后重启"
		if errors.Is(err, conflict) {
			m.storageErr = conflict.Error()
			// A conflicting record has not reached the journal. Keep the
			// review mandatory across a restart if storage itself is healthy.
			_ = m.journal.write(Event{Kind: "REVIEW", Source: "LOCAL", TS: time.Now().UTC(), Reason: m.storageErr})
		}
		return errors.New(m.storageErr)
	}
	return nil
}

func (m *Monitor) reviewLocked(reason string) {
	_ = m.recordLocked(Event{Kind: "REVIEW", Source: "LOCAL", TS: time.Now().UTC(), Reason: reason})
}

// An unknown fill raises a review even if an entry and exit entirely between
// two snapshots leave the net position unchanged. Never infer ownership from
// a user-supplied client ID prefix.
func (m *Monitor) record(e Event) error {
	key, err := eventKey(e)
	if err != nil {
		return err
	}
	classifying := false
	if e.Kind == "FILL" {
		m.mu.Lock()
		_, seen := m.journal.seen[key]
		if !seen {
			classifying = true
			m.classifying++
		}
		m.mu.Unlock()
		if !seen {
			e.External = m.owns == nil || !m.owns(e.Symbol, e.ClientID, e.OrderID)
		}
	}
	m.mu.Lock()
	if classifying {
		m.classifying--
	}
	_, dup := m.journal.seen[key]
	err = m.recordLocked(e)
	if !dup && err == nil && e.Kind != "FUNDING_FEE" {
		m.revision++
		if e.Source == "WS" && e.TS.After(m.lastEvent) {
			m.lastEvent = e.TS
		}
	}
	m.mu.Unlock()
	if err != nil || !dup {
		if e.Kind != "FUNDING_FEE" {
			m.RequestRefresh()
		}
		m.notify()
	}
	return err
}

// Fills returns a point-in-time copy of journaled fills, including individual
// partial fills. Its presence alone does not establish terminal order status.
func (m *Monitor) Fills(symbol string, orderID int64) []Event {
	out := []Event{}
	m.mu.Lock()
	for _, e := range m.journal.seen {
		if e.Kind == "FILL" && e.Symbol == symbol && e.OrderID == orderID {
			out = append(out, e)
		}
	}
	m.mu.Unlock()
	slices.SortFunc(out, func(x, y Event) int {
		if c := x.TS.Compare(y.TS); c != 0 {
			return c
		}
		return cmp.Compare(x.TradeID, y.TradeID)
	})
	return out
}
