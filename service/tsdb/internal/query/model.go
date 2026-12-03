// Package query implements POST/GET /api/query: request validation, OpenTSDB parameter parsing,
// grouping, cross-series aggregation, fill and response formatting. Storage access goes through the
// Backend interface (ClickHouse SQL lives in package store).
//
// The rules are documented in DESIGN.md "Query API".
package query

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"true-pms-online/service/tsdb/internal/jsonw"
)

// ValidationError is a malformed request body (HTTP 400), worded like pydantic's first error.
type ValidationError struct {
	Loc []string
	Msg string
}

func (e *ValidationError) Error() string {
	return "invalid request: " + strings.Join(e.Loc, ".") + ": " + e.Msg
}

func verr(msg string, loc ...string) error { return &ValidationError{Loc: loc, Msg: msg} }

// Tags is the `tags` map, in request order (it decides the group-by key order, as in Python dicts).
type Tags struct {
	Keys []string
	Vals []string
}

func (t *Tags) Set(k, v string) {
	for i, kk := range t.Keys {
		if kk == k {
			t.Vals[i] = v
			return
		}
	}
	t.Keys = append(t.Keys, k)
	t.Vals = append(t.Vals, v)
}

func (t Tags) Obj() jsonw.Obj {
	o := make(jsonw.Obj, len(t.Keys))
	for i, k := range t.Keys {
		o[i] = jsonw.KV{K: k, V: t.Vals[i]}
	}
	return o
}

type FilterIn struct {
	Type    string
	Tagk    string
	Filter  string
	GroupBy bool
}

type SubQueryIn struct {
	Metric       string
	Aggregator   string
	Downsample   *string
	Tags         Tags
	Filters      []FilterIn
	ExplicitTags bool
	Rate         bool
	RateOptions  jsonw.Raw // nil when absent or null
}

// Dump is pydantic's model_dump(): every field, in declaration order (used by showQuery).
func (q *SubQueryIn) Dump() jsonw.Obj {
	fs := make([]jsonw.Obj, len(q.Filters))
	for i, f := range q.Filters {
		fs[i] = jsonw.Obj{{K: "type", V: f.Type}, {K: "tagk", V: f.Tagk}, {K: "filter", V: f.Filter}, {K: "groupBy", V: f.GroupBy}}
	}
	return jsonw.Obj{
		{K: "metric", V: q.Metric}, {K: "aggregator", V: q.Aggregator}, {K: "downsample", V: q.Downsample},
		{K: "tags", V: q.Tags.Obj()}, {K: "filters", V: fs}, {K: "explicitTags", V: q.ExplicitTags},
		{K: "rate", V: q.Rate}, {K: "rateOptions", V: q.RateOptions},
	}
}

// TimeVal is `start` / `end`: epoch number, numeric string, "now" or "<n><unit>-ago".
type TimeVal struct {
	Set   bool
	Num   json.Number // set for JSON numbers
	Str   string      // set for strings
	IsStr bool
}

// Raw is the value as JSON, for forwarding to OpenTSDB unchanged.
func (t TimeVal) Raw() jsonw.Raw {
	if !t.Set {
		return nil
	}
	if t.IsStr {
		return jsonw.AppendString(nil, t.Str)
	}
	return jsonw.Raw(t.Num)
}

type QueryIn struct {
	Start        TimeVal
	End          TimeVal
	Queries      []SubQueryIn
	MsResolution bool
	Arrays       bool
	ShowQuery    bool
	Dedup        bool // extension: false skips duplicate removal on very large scans
}

// ---- decoding -------------------------------------------------------------------------------

func isNull(r json.RawMessage) bool { return len(r) == 0 || string(r) == "null" }

func decodeObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || t[0] != '{' {
		return nil, false
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(t, &m); err != nil {
		return nil, false
	}
	return m, true
}

func decodeString(raw json.RawMessage, loc ...string) (string, error) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || t[0] != '"' {
		return "", verr("Input should be a valid string", loc...)
	}
	var s string
	if err := json.Unmarshal(t, &s); err != nil {
		return "", verr("Input should be a valid string", loc...)
	}
	return s, nil
}

// decodeBool accepts what pydantic's lax bool accepts from JSON.
func decodeBool(raw json.RawMessage, loc ...string) (bool, error) {
	t := bytes.TrimSpace(raw)
	switch string(t) {
	case "true", "1", "1.0":
		return true, nil
	case "false", "0", "0.0":
		return false, nil
	}
	if len(t) > 0 && t[0] == '"' {
		var s string
		if json.Unmarshal(t, &s) == nil {
			if b, ok := LaxBool(s); ok {
				return b, nil
			}
		}
		return false, verr("Input should be a valid boolean, unable to interpret input", loc...)
	}
	return false, verr("Input should be a valid boolean", loc...)
}

// LaxBool parses the strings pydantic (and FastAPI query parameters) accept as booleans.
func LaxBool(s string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "on", "t", "true", "y", "yes":
		return true, true
	case "0", "off", "f", "false", "n", "no":
		return false, true
	}
	return false, false
}

func decodeTime(raw json.RawMessage, loc string) (TimeVal, error) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 {
		return TimeVal{}, verr("Field required", loc)
	}
	switch c := t[0]; {
	case c == '"':
		var s string
		if err := json.Unmarshal(t, &s); err != nil {
			return TimeVal{}, verr("Input should be a valid string", loc)
		}
		return TimeVal{Set: true, Str: s, IsStr: true}, nil
	case c == '-' || c >= '0' && c <= '9':
		var n json.Number
		if err := json.Unmarshal(t, &n); err != nil {
			return TimeVal{}, verr("Input should be a valid number", loc)
		}
		return TimeVal{Set: true, Num: n}, nil
	}
	return TimeVal{}, verr("Input should be a valid integer, number or string", loc)
}

// decodeTags reads the tags object keeping key order (a later duplicate key replaces the value
// but keeps the first position, as a Python dict does).
func decodeTags(raw json.RawMessage, loc ...string) (Tags, error) {
	var out Tags
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return out, verr("Input should be a valid dictionary", loc...)
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return out, verr("Input should be a valid dictionary", loc...)
		}
		k, _ := kt.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return out, verr("Input should be a valid dictionary", loc...)
		}
		s, err := decodeString(v, append(append([]string{}, loc...), k)...)
		if err != nil {
			return out, err
		}
		out.Set(k, s)
	}
	return out, nil
}

func decodeList(raw json.RawMessage, loc ...string) ([]json.RawMessage, error) {
	t := bytes.TrimSpace(raw)
	var items []json.RawMessage
	if len(t) == 0 || t[0] != '[' || json.Unmarshal(t, &items) != nil {
		return nil, verr("Input should be a valid list", loc...)
	}
	return items, nil
}

func decodeFilter(raw json.RawMessage, loc ...string) (FilterIn, error) {
	var f FilterIn
	m, ok := decodeObject(raw)
	if !ok {
		return f, verr("Input should be a valid dictionary or instance of FilterIn", loc...)
	}
	sub := func(k string) []string { return append(append([]string{}, loc...), k) }
	for _, fld := range []struct {
		k   string
		dst *string
	}{{"type", &f.Type}, {"tagk", &f.Tagk}, {"filter", &f.Filter}} {
		v, ok := m[fld.k]
		if !ok {
			return f, verr("Field required", sub(fld.k)...)
		}
		s, err := decodeString(v, sub(fld.k)...)
		if err != nil {
			return f, err
		}
		*fld.dst = s
	}
	if v, ok := m["groupBy"]; ok {
		b, err := decodeBool(v, sub("groupBy")...)
		if err != nil {
			return f, err
		}
		f.GroupBy = b
	}
	return f, nil
}

func decodeSub(raw json.RawMessage, loc ...string) (SubQueryIn, error) {
	var q SubQueryIn
	m, ok := decodeObject(raw)
	if !ok {
		return q, verr("Input should be a valid dictionary or instance of SubQueryIn", loc...)
	}
	sub := func(k string) []string { return append(append([]string{}, loc...), k) }
	for _, fld := range []struct {
		k   string
		dst *string
	}{{"metric", &q.Metric}, {"aggregator", &q.Aggregator}} {
		v, ok := m[fld.k]
		if !ok {
			return q, verr("Field required", sub(fld.k)...)
		}
		s, err := decodeString(v, sub(fld.k)...)
		if err != nil {
			return q, err
		}
		*fld.dst = s
	}
	if v, ok := m["downsample"]; ok && !isNull(v) {
		s, err := decodeString(v, sub("downsample")...)
		if err != nil {
			return q, err
		}
		q.Downsample = &s
	}
	if v, ok := m["tags"]; ok {
		t, err := decodeTags(v, sub("tags")...)
		if err != nil {
			return q, err
		}
		q.Tags = t
	}
	if v, ok := m["filters"]; ok {
		items, err := decodeList(v, sub("filters")...)
		if err != nil {
			return q, err
		}
		for i, it := range items {
			f, err := decodeFilter(it, append(sub("filters"), strconv.Itoa(i))...)
			if err != nil {
				return q, err
			}
			q.Filters = append(q.Filters, f)
		}
	}
	for _, fld := range []struct {
		k   string
		dst *bool
	}{{"explicitTags", &q.ExplicitTags}, {"rate", &q.Rate}} {
		if v, ok := m[fld.k]; ok {
			b, err := decodeBool(v, sub(fld.k)...)
			if err != nil {
				return q, err
			}
			*fld.dst = b
		}
	}
	if v, ok := m["rateOptions"]; ok && !isNull(v) {
		if _, ok := decodeObject(v); !ok {
			return q, verr("Input should be a valid dictionary", sub("rateOptions")...)
		}
		var buf bytes.Buffer
		_ = json.Compact(&buf, v)
		q.RateOptions = buf.Bytes()
	}
	return q, nil
}

// DecodeQuery parses a POST /api/query body. Unknown fields are ignored.
func DecodeQuery(body []byte) (*QueryIn, error) {
	if !json.Valid(body) {
		var x any
		err := json.Unmarshal(body, &x)
		return nil, verr(fmt.Sprintf("Invalid JSON: %v", err))
	}
	m, ok := decodeObject(body)
	if !ok {
		return nil, verr("Input should be an object")
	}
	req := &QueryIn{Dedup: true}
	v, ok := m["start"]
	if !ok {
		return nil, verr("Field required", "start")
	}
	var err error
	if req.Start, err = decodeTime(v, "start"); err != nil {
		return nil, err
	}
	if v, ok := m["end"]; ok && !isNull(v) {
		if req.End, err = decodeTime(v, "end"); err != nil {
			return nil, err
		}
	}
	v, ok = m["queries"]
	if !ok {
		return nil, verr("Field required", "queries")
	}
	items, err := decodeList(v, "queries")
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, verr("List should have at least 1 item after validation, not 0", "queries")
	}
	for i, it := range items {
		q, err := decodeSub(it, "queries", strconv.Itoa(i))
		if err != nil {
			return nil, err
		}
		req.Queries = append(req.Queries, q)
	}
	for _, fld := range []struct {
		k   string
		dst *bool
	}{{"msResolution", &req.MsResolution}, {"arrays", &req.Arrays}, {"showQuery", &req.ShowQuery}, {"dedup", &req.Dedup}} {
		if v, ok := m[fld.k]; ok {
			b, err := decodeBool(v, fld.k)
			if err != nil {
				return nil, err
			}
			*fld.dst = b
		}
	}
	return req, nil
}
