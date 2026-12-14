package eusocia

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
)

// WireKind identifies the JSON token kind stored inside a WireValue.
type WireKind int

const (
	WireNull WireKind = iota
	WireBool
	WireNumber
	WireString
	WireArray
	WireObjectKind
)

// WireValue preserves exact JSON presence and numeric representation.
type WireValue struct {
	Kind      WireKind
	Bool      bool
	RawNumber string
	Str       string
	Array     []WireValue
	Object    *WireObject
}

// WireField stores one JSON object key/value pair in source order.
type WireField struct {
	Key   string
	Value WireValue
}

// WireObject stores ordered JSON object fields without losing key presence or
// numeric spelling.
type WireObject struct {
	Fields []WireField
}

func (o *WireObject) field(key string) (WireValue, bool) {
	if o == nil {
		return WireValue{}, false
	}
	for _, f := range o.Fields {
		if f.Key == key {
			return f.Value, true
		}
	}
	return WireValue{}, false
}

// DecodeWireJSON decodes a JSON object into a presence- and order-preserving
// WireObject, rejecting duplicate keys and trailing data.
func DecodeWireJSON(data []byte) (*WireObject, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()

	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("decode wire json: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil, fmt.Errorf("decode wire json: root must be a JSON object")
	}
	obj, err := decodeWireObjectBody(dec)
	if err != nil {
		return nil, fmt.Errorf("decode wire json: %w", err)
	}
	if extra, err := dec.Token(); err != io.EOF {
		if err != nil {
			return nil, fmt.Errorf("decode wire json: trailing token: %w", err)
		}
		return nil, fmt.Errorf("decode wire json: unexpected trailing token %v", extra)
	}
	return obj, nil
}

func decodeWireValue(dec *json.Decoder) (WireValue, error) {
	tok, err := dec.Token()
	if err != nil {
		return WireValue{}, err
	}
	return decodeWireToken(dec, tok)
}

func decodeWireToken(dec *json.Decoder, tok json.Token) (WireValue, error) {
	switch v := tok.(type) {
	case nil:
		return WireValue{Kind: WireNull}, nil
	case bool:
		return WireValue{Kind: WireBool, Bool: v}, nil
	case json.Number:
		raw := v.String()
		if _, err := strconv.ParseFloat(raw, 64); err != nil {
			return WireValue{}, fmt.Errorf("invalid number %q: %w", raw, err)
		}
		return WireValue{Kind: WireNumber, RawNumber: raw}, nil
	case string:
		return WireValue{Kind: WireString, Str: v}, nil
	case json.Delim:
		switch v {
		case '{':
			obj, err := decodeWireObjectBody(dec)
			if err != nil {
				return WireValue{}, err
			}
			return WireValue{Kind: WireObjectKind, Object: obj}, nil
		case '[':
			arr, err := decodeWireArrayBody(dec)
			if err != nil {
				return WireValue{}, err
			}
			return WireValue{Kind: WireArray, Array: arr}, nil
		default:
			return WireValue{}, fmt.Errorf("unexpected delimiter %q", v)
		}
	default:
		return WireValue{}, fmt.Errorf("unexpected JSON token %T", tok)
	}
}

func decodeWireObjectBody(dec *json.Decoder) (*WireObject, error) {
	obj := &WireObject{}
	seen := make(map[string]struct{})
	for dec.More() {
		ktok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := ktok.(string)
		if !ok {
			return nil, fmt.Errorf("expected object key string, got %T", ktok)
		}
		if _, dup := seen[key]; dup {
			return nil, fmt.Errorf("duplicate key %q", key)
		}
		seen[key] = struct{}{}
		val, err := decodeWireValue(dec)
		if err != nil {
			return nil, fmt.Errorf("key %q: %w", key, err)
		}
		obj.Fields = append(obj.Fields, WireField{Key: key, Value: val})
	}
	end, err := dec.Token()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("unterminated JSON object")
		}
		return nil, err
	}
	if delim, ok := end.(json.Delim); !ok || delim != '}' {
		return nil, fmt.Errorf("expected closing '}', got %v", end)
	}
	return obj, nil
}

func decodeWireArrayBody(dec *json.Decoder) ([]WireValue, error) {
	arr := make([]WireValue, 0)
	for dec.More() {
		val, err := decodeWireValue(dec)
		if err != nil {
			return nil, err
		}
		arr = append(arr, val)
	}
	end, err := dec.Token()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("unterminated JSON array")
		}
		return nil, err
	}
	if delim, ok := end.(json.Delim); !ok || delim != ']' {
		return nil, fmt.Errorf("expected closing ']', got %v", end)
	}
	return arr, nil
}
