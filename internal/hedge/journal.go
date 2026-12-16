package hedge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"binance-trader/internal/store"
)

func writeJSON(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

type diskBook struct {
	Binding string `json:"account"`
	State   State  `json:"state"`
}

type journal struct {
	dir       string
	bind      string
	lock      *os.File
	lastEvent uint64
}

func (j *journal) Save(s State) error {
	if err := writeJSON(filepath.Join(j.dir, "state.json"), diskBook{j.bind, s}); err != nil {
		return err
	}
	if s.Sequence == j.lastEvent {
		return nil
	}
	if len(s.Recent) == 0 {
		return errors.New("状态与审计序号不一致")
	}
	f, err := os.OpenFile(filepath.Join(j.dir, "events.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	e := struct {
		Seq uint64 `json:"seq"`
		Event
	}{s.Sequence, s.Recent[len(s.Recent)-1]}
	if err = json.NewEncoder(f).Encode(e); err == nil {
		err = f.Sync()
	}
	cErr := f.Close()
	if err != nil {
		return err
	}
	j.lastEvent = s.Sequence
	return cErr
}

func (b *Book) attach(dir, id string) (*journal, error) {
	if id == "" || dir == "" {
		return nil, errors.New("需要配对账本目录和账户标识")
	}
	f, err := store.LockWriter(dir)
	if err != nil {
		return nil, err
	}
	attached := false
	defer func() {
		if !attached {
			f.Close()
		}
	}()
	fingerprint := sha256.Sum256([]byte(b.Mode + "|" + id))
	j := &journal{dir: dir, bind: hex.EncodeToString(fingerprint[:]), lock: f}
	data, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err == nil {
		var d diskBook
		if err = json.Unmarshal(data, &d); err != nil {
			return nil, err
		}
		s := d.State
		if d.Binding != j.bind || s.Version != 1 || s.Mode != b.Mode || s.Positions == nil || s.Cooldowns == nil {
			return nil, errors.New("配对账本账户、版本或模式不匹配")
		}
		for sym, p := range s.Positions {
			allowed := b.cfg.Symbols
			if !slices.Contains(allowed, sym) || p == nil || p.Plan.Symbol != sym || p.Fees == nil || p.Perp < 0 || p.Loan < 0 || s.Cooldowns[sym] == 0 || !okQty(p.Plan.Qty) || (p.Phase != "OPEN" && p.Phase != "EXITING" && p.Phase != "OPENING") {
				return nil, fmt.Errorf("未覆盖存量标的或账本异常 %s", sym)
			}
			if p.Phase == "OPEN" && (!almost(p.Perp, p.Sold) || !almost(p.Sold, p.Loan) || p.Loan <= 0) {
				return nil, fmt.Errorf("持仓不匹配 %s", sym)
			}
			// A stopped process may have lost the opportunity to hedge. Always
			// verify the last instruction before reducing any remaining exposure.
			if p.Phase == "OPENING" {
				p.Phase = "EXITING"
				p.Reason = "重启后回收未完成开仓"
				s.Review = p.Reason
			}
		}
		if s.Pending != nil && (s.Positions[s.Pending.Symbol] == nil || s.Pending.ID == "") {
			return nil, errors.New("账本未决指令无对应仓位")
		}
		for sym, r := range s.Waiting {
			if r == nil || r.Symbol != sym || r.ID == "" || s.Positions[sym] == nil || s.Pending != nil && s.Pending.Symbol == sym {
				return nil, errors.New("未决指令冲突")
			}
		}
		if len(s.Positions) == 0 {
			return nil, errors.New("没有存量仓位，无需启动退出服务")
		}
		b.State = s
		j.lastEvent = s.Sequence
	} else {
		return nil, fmt.Errorf("退出服务需要既有配对账本 %w", err)
	}
	b.Paused = true
	b.log = j
	if err = b.event("", "START", "策略已退役，仅管理存量退出", nil, nil); err != nil {
		return nil, err
	}
	attached = true
	return j, nil
}
