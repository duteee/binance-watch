package strategyx

import (
	"bytes"
	"encoding/json"
	"fmt"

	"binance-trader/internal/modelsignal"
)

// Decode into a pointer first. The standard decoder accepts null for scalar
// fields and would turn missing observations into apparently real zeroes.
func readField[T any](d *json.Decoder, dst *T) bool {
	var p *T
	if d.Decode(&p) != nil || p == nil {
		return false
	}
	*dst = *p
	return true
}

func (t *Trigger) UnmarshalJSON(raw []byte) error {
	var v Trigger
	ok := modelsignal.DecodeObject(bytes.NewReader(raw), func(key string, d *json.Decoder) bool {
		switch key {
		case "type":
			return readField(d, &v.Type)
		case "edge":
			return readField(d, &v.Edge) && v.Edge != ""
		case "timeframe":
			return readField(d, &v.Timeframe) && v.Timeframe != ""
		case "everySec":
			return readField(d, &v.EverySec) && v.EverySec > 0
		case "profitOnly":
			return readField(d, &v.ProfitOnly)
		case "model":
			return readField(d, &v.Model) && v.Model != ""
		}
		return false
	})
	if !ok {
		return fmt.Errorf("trigger 字段重复、拼写或类型错误，请检查触发事件")
	}
	*t = v
	return nil
}

// Only replay inputs arrive over JSON. The engine constructs barClose
// internally, so callers cannot inject candles or a different timeframe.
func (e *MarketEvent) UnmarshalJSON(raw []byte) error {
	var v MarketEvent
	haveVolume := false
	ok := modelsignal.DecodeObject(bytes.NewReader(raw), func(key string, d *json.Decoder) bool {
		switch key {
		case "type":
			return readField(d, &v.Type)
		case "symbol":
			return readField(d, &v.Symbol)
		case "timeMs":
			return readField(d, &v.TimeMS)
		case "price":
			return readField(d, &v.Price)
		case "volume":
			haveVolume = true
			return readField(d, &v.Volume)
		case "sequence":
			return readField(d, &v.Sequence)
		case "id":
			return readField(d, &v.ID)
		case "model":
			return readField(d, &v.Model) && v.Model != ""
		case "value":
			return d.Decode(&v.Value) == nil && v.Value != nil
		case "features":
			var fields json.RawMessage
			if d.Decode(&fields) != nil {
				return false
			}
			var err error
			v.Features, err = modelsignal.DecodeValues(fields)
			return err == nil
		}
		return false
	})
	if !ok {
		return fmt.Errorf("回放事件字段重复、拼写或类型错误，features 须为 1 至 32 个具名有限数值")
	}
	v.missingVolume = v.Type == TriggerTrade && !haveVolume
	*e = v
	return nil
}
