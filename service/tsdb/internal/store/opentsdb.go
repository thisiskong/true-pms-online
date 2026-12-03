package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sync/errgroup"

	"true-pms-online/service/tsdb/internal/config"
	"true-pms-online/service/tsdb/internal/jsonw"
	"true-pms-online/service/tsdb/internal/query"
)

// OpenTSDB is a read-only pass-through to an existing OpenTSDB (TSDB_BACKEND=opentsdb, OPENTSDB_URL).
//
// The service keeps its own API and response rules; OpenTSDB holds and aggregates the data:
//   - query: each sub-query is sent on its own, concurrently, so an unknown metric or tag value gives an
//     empty result for that sub-query instead of failing the request, and query.index always points at
//     the caller's sub-query. NaN values become null.
//   - suggest: forwarded. OpenTSDB has no per-metric narrowing, so metric= / tagk= are ignored.
//   - health: OpenTSDB's /api/version.
//   - stats: metric names and tag keys from suggest; storage figures and per-metric counts are null.
//   - ingest: not available. The pollers write to OpenTSDB directly.
type OpenTSDB struct {
	url       string
	client    *http.Client
	maxPoints int
	sem       chan struct{}
}

const (
	unknownName = "No such name for" // OpenTSDB's 400 for a metric, tag key or tag value it has never seen
	suggestMax  = 10_000
)

// UpstreamError: OpenTSDB unreachable, timed out, or failed (5xx). Reported as HTTP 502.
type UpstreamError struct{ Msg string }

func (e *UpstreamError) Error() string { return e.Msg }

func OpenOpenTSDB(s *config.Settings) (*OpenTSDB, error) {
	u := strings.TrimRight(s.OpenTSDBURL, "/")
	if u == "" {
		return nil, errors.New("TSDB_BACKEND=opentsdb needs OPENTSDB_URL")
	}
	// Proxy nil: internal traffic never goes through an HTTP(S)_PROXY from the environment.
	tr := &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 32, IdleConnTimeout: 90 * time.Second,
		DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext}
	return &OpenTSDB{url: u, client: &http.Client{Transport: tr, Timeout: time.Duration(s.QueryTimeoutS) * time.Second},
		maxPoints: s.MaxPoints, sem: make(chan struct{}, max(1, s.QueryConcurrency))}, nil
}

func (o *OpenTSDB) Name() string { return "opentsdb" }

func (o *OpenTSDB) Close() error { o.client.CloseIdleConnections(); return nil }

// Label is shown as the "database" in health and stats: the OpenTSDB host and port.
func (o *OpenTSDB) Label() string {
	if u, err := url.Parse(o.url); err == nil && u.Host != "" {
		return u.Host
	}
	return o.url
}

func transportError(err error, what string) error {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &UpstreamError{"OpenTSDB timed out" + what}
	}
	return &UpstreamError{"OpenTSDB unreachable: " + err.Error()}
}

func (o *OpenTSDB) get(ctx context.Context, path string, q url.Values) (int, []byte, error) {
	u := o.url + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, nil, err
	}
	resp, err := o.client.Do(req)
	if err != nil {
		return 0, nil, transportError(err, ": "+path)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, transportError(err, ": "+path)
	}
	return resp.StatusCode, body, nil
}

// Version is OpenTSDB's /api/version object, or nil if it is unreachable or fails.
func (o *OpenTSDB) Version(ctx context.Context) map[string]any {
	code, body, err := o.get(ctx, "/api/version", nil)
	if err != nil || code != 200 {
		return nil
	}
	var v map[string]any
	if json.Unmarshal(sanitizeNaN(body), &v) != nil {
		return nil
	}
	return v
}

func versionOf(v map[string]any) any {
	if v == nil {
		return nil
	}
	return v["version"]
}

func (o *OpenTSDB) Suggest(ctx context.Context, typ, q string, max int, _, _ string) ([]string, error) {
	code, body, err := o.get(ctx, "/api/suggest", url.Values{"type": {typ}, "q": {q}, "max": {strconv.Itoa(max)}})
	if err != nil {
		return nil, err
	}
	if code >= 500 {
		return nil, &UpstreamError{"OpenTSDB suggest failed: HTTP " + strconv.Itoa(code)}
	}
	out := []string{}
	if code == 200 {
		_ = json.Unmarshal(body, &out)
	}
	return out, nil
}

// Stats is already in the /api/stats response shape, with null for what OpenTSDB cannot tell.
func (o *OpenTSDB) Stats(ctx context.Context) (jsonw.Obj, error) {
	var metrics, tagks []string
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) { metrics, err = o.Suggest(gctx, "metrics", "", suggestMax, "", ""); return })
	g.Go(func() (err error) { tagks, err = o.Suggest(gctx, "tagk", "", suggestMax, "", ""); return })
	if err := g.Wait(); err != nil {
		return nil, err
	}
	v := o.Version(ctx)
	sort.Strings(metrics)
	sort.Strings(tagks)
	ms := make([]jsonw.Obj, len(metrics))
	for i, m := range metrics {
		// Tag keys are the whole server's: OpenTSDB cannot list them per metric without meta tracking.
		ms[i] = jsonw.Obj{{K: "metric", V: m}, {K: "series", V: nil}, {K: "tag_keys", V: tagks},
			{K: "rows_24h", V: nil}, {K: "last_ts", V: nil}, {K: "last_ingest", V: nil}}
	}
	return jsonw.Obj{
		{K: "backend", V: o.Name()}, {K: "database", V: o.Label()}, {K: "version", V: versionOf(v)},
		{K: "rows", V: nil}, {K: "disk_bytes", V: nil}, {K: "uncompressed_bytes", V: nil}, {K: "parts", V: nil},
		{K: "days", V: nil}, {K: "first_day", V: nil}, {K: "last_day", V: nil}, {K: "series", V: nil},
		{K: "last_ingest", V: nil}, {K: "metrics", V: ms},
	}, nil
}

// HealthExtra: the members /api/health adds for this backend, and whether OpenTSDB answered.
func (o *OpenTSDB) HealthExtra(ctx context.Context) (jsonw.Obj, bool) {
	v := o.Version(ctx)
	return jsonw.Obj{{K: "database", V: o.Label()}, {K: "version", V: versionOf(v)}}, v != nil
}

// ---- query ----------------------------------------------------------------------------------

// upstreamSub is the sub-query as OpenTSDB should get it. OpenTSDB ignores `tags` when the sub-query
// has a `filters` list (even an empty one), so the tags map becomes group-by filters and is not sent.
func upstreamSub(q *query.SubQueryIn) jsonw.Obj {
	var fs []jsonw.Obj
	for _, f := range query.TagsToFilters(q.Tags) {
		fs = append(fs, jsonw.Obj{{K: "type", V: f.Type}, {K: "tagk", V: f.Tagk}, {K: "filter", V: f.Filter}, {K: "groupBy", V: f.GroupBy}})
	}
	for _, f := range q.Filters {
		fs = append(fs, jsonw.Obj{{K: "type", V: f.Type}, {K: "tagk", V: f.Tagk}, {K: "filter", V: f.Filter}, {K: "groupBy", V: f.GroupBy}})
	}
	if fs == nil {
		fs = []jsonw.Obj{}
	}
	d := jsonw.Obj{{K: "metric", V: q.Metric}, {K: "aggregator", V: q.Aggregator}}
	if q.Downsample != nil {
		d = append(d, jsonw.KV{K: "downsample", V: *q.Downsample})
	}
	d = append(d, jsonw.KV{K: "filters", V: fs}, jsonw.KV{K: "explicitTags", V: q.ExplicitTags}, jsonw.KV{K: "rate", V: q.Rate})
	if q.RateOptions != nil {
		d = append(d, jsonw.KV{K: "rateOptions", V: q.RateOptions})
	}
	return d
}

func message(body []byte) string {
	var e struct {
		Error struct {
			Message any `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(sanitizeNaN(body), &e) == nil && e.Error.Message != nil {
		if s, ok := e.Error.Message.(string); ok {
			return jsonw.Truncate(s, 300)
		}
		return jsonw.Truncate(string(jsonw.Marshal(e.Error.Message)), 300)
	}
	return jsonw.Truncate(jsonw.ValidUTF8(body), 300)
}

func (o *OpenTSDB) sub(ctx context.Context, req *query.QueryIn, i int) ([]jsonw.Obj, error) {
	sq := &req.Queries[i]
	body := jsonw.Obj{{K: "start", V: req.Start.Raw()}, {K: "queries", V: []jsonw.Obj{upstreamSub(sq)}},
		{K: "msResolution", V: req.MsResolution}, {K: "arrays", V: req.Arrays}, {K: "showQuery", V: req.ShowQuery}}
	if req.End.Set {
		body = append(body, jsonw.KV{K: "end", V: req.End.Raw()})
	}
	select {
	case o.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, o.url+"/api/query", bytes.NewReader(jsonw.Marshal(body)))
	if err != nil {
		<-o.sem
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	resp, err := o.client.Do(hreq)
	var data []byte
	if err == nil {
		data, err = io.ReadAll(resp.Body)
		resp.Body.Close()
	}
	<-o.sem
	if err != nil {
		return nil, transportError(err, " on "+jsonw.Repr(sq.Metric))
	}
	if resp.StatusCode >= 500 {
		return nil, &UpstreamError{"OpenTSDB failed on " + jsonw.Repr(sq.Metric) + ": HTTP " +
			strconv.Itoa(resp.StatusCode) + ": " + message(data)}
	}
	if resp.StatusCode >= 400 {
		msg := message(data)
		if strings.Contains(msg, unknownName) {
			return nil, nil // unknown metric or tag: nothing matches
		}
		return nil, &query.Error{Msg: "OpenTSDB rejected the query for " + jsonw.Repr(sq.Metric) + ": " + msg}
	}
	var items []json.RawMessage
	if err := json.Unmarshal(sanitizeNaN(data), &items); err != nil {
		return nil, &UpstreamError{"OpenTSDB sent an invalid response for " + jsonw.Repr(sq.Metric)}
	}
	out := make([]jsonw.Obj, 0, len(items))
	for _, it := range items {
		obj, err := decodeObj(it)
		if err != nil {
			return nil, &UpstreamError{"OpenTSDB sent an invalid response for " + jsonw.Repr(sq.Metric)}
		}
		if qv, ok := obj.Get("query"); ok {
			if qraw, ok := qv.(jsonw.Raw); ok {
				if qobj, err := decodeObj(qraw); err == nil {
					obj = obj.Set("query", qobj.Set("index", i))
				}
			}
		}
		out = append(out, obj)
	}
	return out, nil
}

// Query answers a whole request through OpenTSDB.
func (o *OpenTSDB) Query(ctx context.Context, req *query.QueryIn) ([]jsonw.Obj, error) {
	parts := make([][]jsonw.Obj, len(req.Queries))
	g, gctx := errgroup.WithContext(ctx)
	for i := range req.Queries {
		g.Go(func() (err error) { parts[i], err = o.sub(gctx, req, i); return })
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	results := []jsonw.Obj{}
	total := 0
	for _, part := range parts {
		for _, res := range part {
			dps, _ := res.Get("dps")
			clean, n := cleanDPS(dps)
			total += n
			results = append(results, res.Set("dps", clean))
		}
	}
	if total > o.maxPoints {
		return nil, &query.Error{Msg: "the query returns " + strconv.Itoa(total) + " points (limit " +
			strconv.Itoa(o.maxPoints) + "); use a coarser downsample, a shorter range or narrower tags"}
	}
	return results, nil
}

// cleanValue: OpenTSDB writes missing values as "NaN" (a string in 2.4); the service promises null.
func cleanValue(raw json.RawMessage) any {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 {
		return nil
	}
	switch c := t[0]; {
	case c == '"':
		var s string
		if json.Unmarshal(t, &s) != nil {
			return nil
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil
		}
		return f
	case c == '-' || c >= '0' && c <= '9':
		if f, err := strconv.ParseFloat(string(t), 64); err == nil && math.IsInf(f, 0) {
			return nil
		}
	}
	return jsonw.Raw(t)
}

func cleanDPS(v any) (any, int) {
	raw, ok := v.(jsonw.Raw)
	if !ok {
		return v, 0
	}
	t := bytes.TrimSpace(raw)
	if len(t) > 0 && t[0] == '{' {
		obj, err := decodeObj(t)
		if err != nil {
			return v, 0
		}
		for i := range obj {
			obj[i].V = cleanValue(obj[i].V.(jsonw.Raw))
		}
		return obj, len(obj)
	}
	if len(t) > 0 && t[0] == '[' { // arrays=true: [[ts, v], ...]
		var pts []json.RawMessage
		if json.Unmarshal(t, &pts) != nil {
			return v, 0
		}
		out := make([]any, len(pts))
		for i, p := range pts {
			var pair []json.RawMessage
			if json.Unmarshal(p, &pair) != nil || len(pair) < 2 {
				out[i] = jsonw.Raw(p)
				continue
			}
			out[i] = []any{jsonw.Raw(pair[0]), cleanValue(pair[1])}
		}
		return out, len(pts)
	}
	return v, 0
}

// decodeObj reads a JSON object keeping member order; values stay raw.
func decodeObj(raw []byte) (jsonw.Obj, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if tok != json.Delim('{') {
		return nil, errors.New("not an object")
	}
	var out jsonw.Obj
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		k, _ := kt.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		out = out.Set(k, jsonw.Raw(v))
	}
	return out, nil
}

// sanitizeNaN turns the bare NaN / Infinity / -Infinity tokens of older OpenTSDB versions (invalid
// JSON, which Python's json module accepts) into null, leaving strings alone.
func sanitizeNaN(b []byte) []byte {
	if !bytes.Contains(b, []byte("NaN")) && !bytes.Contains(b, []byte("Infinity")) {
		return b
	}
	out := make([]byte, 0, len(b))
	inStr := false
	for i := 0; i < len(b); {
		c := b[i]
		if inStr {
			out = append(out, c)
			if c == '\\' && i+1 < len(b) {
				out = append(out, b[i+1])
				i += 2
				continue
			}
			if c == '"' {
				inStr = false
			}
			i++
			continue
		}
		switch {
		case c == '"':
			inStr = true
		case bytes.HasPrefix(b[i:], []byte("NaN")):
			out = append(out, "null"...)
			i += 3
			continue
		case bytes.HasPrefix(b[i:], []byte("-Infinity")):
			out = append(out, "null"...)
			i += 9
			continue
		case bytes.HasPrefix(b[i:], []byte("Infinity")):
			out = append(out, "null"...)
			i += 8
			continue
		}
		out = append(out, c)
		i++
	}
	if !utf8.Valid(out) {
		return []byte(jsonw.ValidUTF8(out))
	}
	return out
}
