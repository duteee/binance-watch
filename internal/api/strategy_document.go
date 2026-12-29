package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/labstack/echo/v4"
)

// Only submitted drafts use the strict reader. Persisted definitions and
// frozen positions retain their original deserialization path.
func bindStrategyDraft(c echo.Context, dst any) error {
	var raw json.RawMessage
	if err := c.Bind(&raw); err != nil {
		return err
	}
	return decodeStrategyDraft(raw, dst)
}

func decodeStrategyDraft(raw []byte, dst any) error {
	// Unrecognized fields (notably a misspelled trigger) must not silently
	// opt a rule back into the default primary clock.
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return err
	}
	return checkDraftKeys(json.NewDecoder(bytes.NewReader(raw)), reflect.TypeOf(dst), "", "")
}

// encoding/json accepts case-insensitive struct fields. The editor only
// reads the exact JSON tags. Preserve arbitrary user keys in maps, including
// aliases that happen to be the names of strategy fields.
func draftField(parent reflect.Type, key string) reflect.Type {
	if parent.Kind() == reflect.Map {
		return parent.Elem()
	}
	if parent.Kind() != reflect.Struct {
		return nil
	}
	for i := range parent.NumField() {
		f := parent.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == key && name != "" && name != "-" {
			return f.Type
		}
		if f.Anonymous && name == "" {
			if child := draftField(f.Type, key); child != nil {
				return child
			}
		}
	}
	return nil
}

// encoding/json normally keeps the last duplicate, including a second
// trigger that replaces an earlier clock or sets it to null.
func checkDraftKeys(d *json.Decoder, typ reflect.Type, parent, field string) error {
	optional := typ.Kind() == reflect.Pointer
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	t, err := d.Token()
	if err != nil {
		return err
	}
	if t == nil {
		required := field == "trigger" || parent == "params" || parent == "sizing" ||
			field == "workflow" || field == "activation" || parent == "activation" || parent == "workflow" || parent == "moves"
		switch typ.Kind() {
		case reflect.Float64, reflect.Bool, reflect.Int, reflect.Int64:
			required = true
		case reflect.Struct:
			required = required || !optional
		}
		if required {
			return fmt.Errorf("%s 不接受 null，请填写有效配置或省略字段", field)
		}
		return nil
	}
	if parent == "activation" && field == "firstSide" && t == "" {
		return fmt.Errorf("activation.firstSide 请填写 LONG 或 SHORT，或者省略字段")
	}
	if value, ok := t.(string); ok && parent == "params" && (!strings.HasPrefix(value, "$") || len(value) < 2) {
		return fmt.Errorf("params.%s 应填写数值或 $参数名", field)
	}
	switch t {
	case json.Delim('{'):
		seen := make(map[string]bool)
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name := key.(string)
			child := draftField(typ, name)
			if child == nil {
				return fmt.Errorf("策略字段 %q 无效，请核对拼写和大小写", name)
			}
			if seen[name] {
				return fmt.Errorf("策略字段 %q 重复", name)
			}
			seen[name] = true
			// A market alias such as "params" names a source/score object.
			// It does not turn that object's expression into a parameter.
			if field == "sources" || field == "rankings" {
				name = ""
			}
			if err := checkDraftKeys(d, child, field, name); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for d.More() {
			if err := checkDraftKeys(d, typ.Elem(), parent, field); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = d.Token()
	return err
}
