package modelsignal

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
)

// DecodeObject reads a single JSON object and rejects duplicate field names.
// read must consume exactly one value and return whether the field is valid.
func DecodeObject(r io.Reader, read func(string, *json.Decoder) bool) bool {
	d := json.NewDecoder(r)
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] || !read(key, d) {
			return false
		}
		seen[key] = true
	}
	end, err := d.Token()
	return err == nil && end == json.Delim('}') && d.Decode(new(any)) == io.EOF
}

// DecodeValues enforces the same numeric feature format in live submissions
// and replay files. In particular a null score must never turn into zero.
func DecodeValues(raw []byte) (map[string]float64, error) {
	values := make(map[string]float64)
	ok := DecodeObject(bytes.NewReader(raw), func(key string, d *json.Decoder) bool {
		var value *float64
		if len(values) >= 32 || d.Decode(&value) != nil || value == nil {
			return false
		}
		values[key] = *value
		return true
	})
	if !ok || !ValidValues(values) {
		return nil, ErrValues
	}
	return values, nil
}

// ValidValues applies to both live reports and programmatically built replay events.
func ValidValues(values map[string]float64) bool {
	if len(values) == 0 || len(values) > 32 {
		return false
	}
	for key, v := range values {
		if !ValidName(key) || math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return true
}
