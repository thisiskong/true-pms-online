package api

// TSDB_BACKEND=opentsdb against a fake OpenTSDB (httptest): no network needed.

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"true-pms-online/service/tsdb/internal/config"
	"true-pms-online/service/tsdb/internal/store"
)

func fakeOpenTSDB(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/version":
			_, _ = w.Write([]byte(`{"version":"2.4.1-TEST"}`))
		case "/api/suggest":
			out := map[string]string{"metrics": `["out_bw","in_bw"]`, "tagk": `["ip","intf"]`, "tagv": `["10.0.0.1"]`}
			_, _ = w.Write([]byte(out[r.URL.Query().Get("type")]))
		case "/api/query":
			var body struct {
				Queries   []map[string]any
				ShowQuery bool
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.Queries) != 1 {
				t.Errorf("one sub-query per request, got %d", len(body.Queries))
			}
			sq := body.Queries[0]
			if _, ok := sq["tags"]; ok {
				t.Error("tags must be sent as filters: OpenTSDB ignores tags when filters is present")
			}
			switch {
			case sq["metric"] == "nosuch":
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"error":{"code":400,"message":"No such name for 'metrics': 'nosuch'"}}`))
				return
			case sq["aggregator"] == "bogus":
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"error":{"code":400,"message":"No such aggregation function: bogus"}}`))
				return
			}
			tags := map[string]any{}
			for _, f := range sq["filters"].([]any) {
				fm := f.(map[string]any)
				tags[fm["tagk"].(string)] = fm["filter"]
			}
			res := map[string]any{"metric": sq["metric"], "tags": tags, "aggregateTags": []any{},
				"dps": map[string]any{"1000": 1.5, "2000": "NaN"}}
			if body.ShowQuery {
				q := map[string]any{"index": 0} // OpenTSDB numbers within the request it got
				for k, v := range sq {
					q[k] = v
				}
				res["query"] = q
			}
			b, _ := json.Marshal([]any{res})
			if sq["metric"] == "bare_nan" { // OpenTSDB < 2.4 writes NaN unquoted (invalid JSON)
				b = bytes.ReplaceAll(b, []byte(`"NaN"`), []byte(`NaN`))
			}
			_, _ = w.Write(b)
		default:
			w.WriteHeader(404)
		}
	}))
}

func openTSDBServer(t *testing.T, upstream string, maxPoints int) http.Handler {
	s := &config.Settings{Backend: "opentsdb", OpenTSDBURL: upstream, QueryTimeoutS: 5, QueryConcurrency: 4,
		MaxPoints: maxPoints, SeriesCache: 10, IngestConcurrency: 1, MaxBody: 1 << 20}
	ot, err := store.OpenOpenTSDB(s)
	if err != nil {
		t.Fatal(err)
	}
	return New(s, nil, ot, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func call(hh http.Handler, method, target string, body any) (int, map[string]any, []any) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, target, rd)
	w := httptest.NewRecorder()
	hh.ServeHTTP(w, req)
	var obj map[string]any
	var arr []any
	_ = json.Unmarshal(w.Body.Bytes(), &obj)
	_ = json.Unmarshal(w.Body.Bytes(), &arr)
	return w.Code, obj, arr
}

func TestOpenTSDBHealth(t *testing.T) {
	up := fakeOpenTSDB(t)
	defer up.Close()
	hh := openTSDBServer(t, up.URL, 1000)
	code, r, _ := call(hh, "GET", "/api/health", nil)
	u, _ := url.Parse(up.URL)
	if code != 200 || r["status"] != "ok" || r["backend"] != "opentsdb" || r["version"] != "2.4.1-TEST" || r["database"] != u.Host {
		t.Fatal(code, r)
	}
}

func TestOpenTSDBQueryIndexNaNAndUnknownMetric(t *testing.T) {
	up := fakeOpenTSDB(t)
	defer up.Close()
	hh := openTSDBServer(t, up.URL, 1000)
	code, _, res := call(hh, "POST", "/api/query", map[string]any{"start": "1h-ago", "showQuery": true, "queries": []any{
		map[string]any{"metric": "nosuch", "aggregator": "sum"},
		map[string]any{"metric": "in_bw", "aggregator": "sum", "tags": map[string]any{"ip": "10.0.0.1"}},
	}})
	if code != 200 || len(res) != 1 {
		t.Fatal(code, res)
	}
	r := res[0].(map[string]any)
	if r["query"].(map[string]any)["index"] != 1.0 { // the caller's position, not OpenTSDB's
		t.Error(r["query"])
	}
	if !reflect.DeepEqual(r["dps"], map[string]any{"1000": 1.5, "2000": nil}) { // "NaN" -> null
		t.Error(r["dps"])
	}
	if !reflect.DeepEqual(r["tags"], map[string]any{"ip": "10.0.0.1"}) { // tags went upstream as a filter
		t.Error(r["tags"])
	}
	_, _, res = call(hh, "POST", "/api/query", map[string]any{"start": "1h-ago", "queries": []any{
		map[string]any{"metric": "bare_nan", "aggregator": "sum"}}})
	if len(res) != 1 || !reflect.DeepEqual(res[0].(map[string]any)["dps"], map[string]any{"1000": 1.5, "2000": nil}) {
		t.Error("bare NaN", res)
	}
}

func TestOpenTSDBGetFormAndRejection(t *testing.T) {
	up := fakeOpenTSDB(t)
	defer up.Close()
	hh := openTSDBServer(t, up.URL, 1000)
	code, _, res := call(hh, "GET", "/api/query?"+url.Values{"start": {"1h-ago"}, "m": {"sum:in_bw{ip=10.0.0.1}"}}.Encode(), nil)
	if code != 200 || !reflect.DeepEqual(res[0].(map[string]any)["tags"], map[string]any{"ip": "10.0.0.1"}) {
		t.Fatal(code, res)
	}
	code, r, _ := call(hh, "POST", "/api/query", map[string]any{"start": "1h-ago", "queries": []any{
		map[string]any{"metric": "in_bw", "aggregator": "bogus"}}})
	if code != 400 || !strings.Contains(r["error"].(map[string]any)["message"].(string), "bogus") {
		t.Fatal(code, r)
	}
}

func TestOpenTSDBPointLimit(t *testing.T) {
	up := fakeOpenTSDB(t)
	defer up.Close()
	hh := openTSDBServer(t, up.URL, 1)
	code, r, _ := call(hh, "POST", "/api/query", map[string]any{"start": "1h-ago", "queries": []any{
		map[string]any{"metric": "in_bw", "aggregator": "sum"}}})
	if code != 400 || !strings.Contains(r["error"].(map[string]any)["message"].(string), "limit 1") {
		t.Fatal(code, r)
	}
}

func TestOpenTSDBStatsSuggestIngest(t *testing.T) {
	up := fakeOpenTSDB(t)
	defer up.Close()
	hh := openTSDBServer(t, up.URL, 1000)
	_, s, _ := call(hh, "GET", "/api/stats", nil)
	ms := s["metrics"].([]any)
	m0 := ms[0].(map[string]any)
	if s["backend"] != "opentsdb" || s["rows"] != nil || s["disk_bytes"] != nil || m0["metric"] != "in_bw" ||
		ms[1].(map[string]any)["metric"] != "out_bw" || !reflect.DeepEqual(m0["tag_keys"], []any{"intf", "ip"}) || m0["series"] != nil {
		t.Fatal(s)
	}
	_, _, sug := call(hh, "GET", "/api/suggest?type=tagv&tagk=ip", nil)
	if !reflect.DeepEqual(sug, []any{"10.0.0.1"}) {
		t.Fatal(sug)
	}
	if code, _, _ := call(hh, "POST", "/api/ingest", "in_bw 1 1 ip=10.0.0.1"); code != 501 {
		t.Fatal(code)
	}
}

func TestOpenTSDBUpstreamDownIs502(t *testing.T) {
	up := fakeOpenTSDB(t)
	up.Close() // nothing listens there any more
	hh := openTSDBServer(t, up.URL, 1000)
	if code, _, _ := call(hh, "GET", "/api/health", nil); code != 503 {
		t.Fatal(code)
	}
	if code, _, _ := call(hh, "POST", "/api/query", map[string]any{"start": "1h-ago", "queries": []any{
		map[string]any{"metric": "in_bw", "aggregator": "sum"}}}); code != 502 {
		t.Fatal(code)
	}
}
