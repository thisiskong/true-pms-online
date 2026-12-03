// Package jsonw writes JSON with a fixed key order and a fixed number format.
//
// The format is the one the service has always answered with (it began as a Python service using
// orjson), so clients see stable bytes: object keys keep the order the code builds them in, floats
// are written like orjson writes them (81234567.0, 1e+16, 1e-7), NaN and ±Inf become null, and
// strings are escaped like orjson (only ", \ and control characters; non-ASCII stays UTF-8).
package jsonw

import (
	"encoding/json"
	"math"
	"strconv"
	"unicode/utf8"
)

// KV is one member of an ordered object.
type KV struct {
	K string
	V any
}

// Obj is a JSON object whose members are written in slice order.
type Obj []KV

// Get returns the value of key k, if present.
func (o Obj) Get(k string) (any, bool) {
	for _, kv := range o {
		if kv.K == k {
			return kv.V, true
		}
	}
	return nil, false
}

// Set replaces the value of k in place, or appends k (dict assignment semantics).
func (o Obj) Set(k string, v any) Obj {
	for i := range o {
		if o[i].K == k {
			o[i].V = v
			return o
		}
	}
	return append(o, KV{k, v})
}

// Raw is pre-encoded JSON, written as is.
type Raw = json.RawMessage

// Marshal encodes v. Supported: nil, bool, string, ints, float64, *float64, *string, Obj, []any,
// []string, []Obj, [][2]any, map[string]string (written in sorted order is NOT done: use Obj for order),
// Raw, and json.Marshaler as a fallback through encoding/json.
func Marshal(v any) []byte {
	return Append(make([]byte, 0, 256), v)
}

func Append(b []byte, v any) []byte {
	switch x := v.(type) {
	case nil:
		return append(b, "null"...)
	case bool:
		if x {
			return append(b, "true"...)
		}
		return append(b, "false"...)
	case string:
		return AppendString(b, x)
	case *string:
		if x == nil {
			return append(b, "null"...)
		}
		return AppendString(b, *x)
	case int:
		return strconv.AppendInt(b, int64(x), 10)
	case int64:
		return strconv.AppendInt(b, x, 10)
	case uint32:
		return strconv.AppendUint(b, uint64(x), 10)
	case uint64:
		return strconv.AppendUint(b, x, 10)
	case float64:
		return AppendFloat(b, x)
	case *float64:
		if x == nil {
			return append(b, "null"...)
		}
		return AppendFloat(b, *x)
	case *int64:
		if x == nil {
			return append(b, "null"...)
		}
		return strconv.AppendInt(b, *x, 10)
	case Obj:
		b = append(b, '{')
		for i, kv := range x {
			if i > 0 {
				b = append(b, ',')
			}
			b = AppendString(b, kv.K)
			b = append(b, ':')
			b = Append(b, kv.V)
		}
		return append(b, '}')
	case []Obj:
		b = append(b, '[')
		for i, e := range x {
			if i > 0 {
				b = append(b, ',')
			}
			b = Append(b, e)
		}
		return append(b, ']')
	case []any:
		b = append(b, '[')
		for i, e := range x {
			if i > 0 {
				b = append(b, ',')
			}
			b = Append(b, e)
		}
		return append(b, ']')
	case []string:
		b = append(b, '[')
		for i, e := range x {
			if i > 0 {
				b = append(b, ',')
			}
			b = AppendString(b, e)
		}
		return append(b, ']')
	case Raw:
		if len(x) == 0 {
			return append(b, "null"...)
		}
		return append(b, x...)
	case Appender:
		return x.AppendJSON(b)
	default:
		enc, err := json.Marshal(x)
		if err != nil {
			return append(b, "null"...)
		}
		return append(b, enc...)
	}
}

// Appender lets a type write itself (used for large dps maps without building an Obj).
type Appender interface {
	AppendJSON(b []byte) []byte
}

// AppendFloat writes f like orjson; NaN and ±Inf as null.
func AppendFloat(b []byte, f float64) []byte {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return append(b, "null"...)
	}
	if f == 0 {
		if math.Signbit(f) {
			return append(b, "-0.0"...)
		}
		return append(b, "0.0"...)
	}
	if f < 0 {
		b = append(b, '-')
		f = -f
	}
	// Shortest round-trip digits and exponent: d.ddde±XX
	var tmp [32]byte
	e := strconv.AppendFloat(tmp[:0], f, 'e', -1, 64)
	var digits []byte
	exp := 0
	i := 0
	for ; i < len(e) && e[i] != 'e'; i++ {
		if e[i] != '.' {
			digits = append(digits, e[i])
		}
	}
	exp, _ = strconv.Atoi(string(e[i+1:]))
	n := len(digits)
	kk := exp + 1 // position of the decimal point relative to the first digit
	switch {
	case kk >= n && kk <= 16: // integer: digits, zeros, ".0"
		b = append(b, digits...)
		for j := n; j < kk; j++ {
			b = append(b, '0')
		}
		return append(b, ".0"...)
	case kk > 0 && kk <= 16: // decimal point inside the digits
		b = append(b, digits[:kk]...)
		b = append(b, '.')
		return append(b, digits[kk:]...)
	case kk > -5 && kk <= 0: // 0.000ddd
		b = append(b, "0."...)
		for j := kk; j < 0; j++ {
			b = append(b, '0')
		}
		return append(b, digits...)
	default: // scientific: 1e+16, 1.5e-7
		b = append(b, digits[0])
		if n > 1 {
			b = append(b, '.')
			b = append(b, digits[1:]...)
		}
		b = append(b, 'e')
		if kk-1 > 0 {
			b = append(b, '+')
		}
		return strconv.AppendInt(b, int64(kk-1), 10)
	}
}

const hex = "0123456789abcdef"

// AppendString writes s as a JSON string, escaping like orjson. Invalid UTF-8 becomes U+FFFD.
func AppendString(b []byte, s string) []byte {
	b = append(b, '"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if c >= 0x20 && c != '"' && c != '\\' {
				i++
				continue
			}
			b = append(b, s[start:i]...)
			switch c {
			case '"':
				b = append(b, '\\', '"')
			case '\\':
				b = append(b, '\\', '\\')
			case '\n':
				b = append(b, '\\', 'n')
			case '\r':
				b = append(b, '\\', 'r')
			case '\t':
				b = append(b, '\\', 't')
			case '\b':
				b = append(b, '\\', 'b')
			case '\f':
				b = append(b, '\\', 'f')
			default:
				b = append(b, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			b = append(b, s[start:i]...)
			b = append(b, "�"...)
			i++
			start = i
			continue
		}
		i += size
	}
	b = append(b, s[start:]...)
	return append(b, '"')
}
