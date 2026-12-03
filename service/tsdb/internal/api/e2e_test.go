package api

// End-to-end: the real HTTP handler against ClickHouse (native protocol), in a throwaway database
// tsdb_test.
// Needs CH_USER / CH_PASSWORD (environment or service/tsdb/.env) and CH_NATIVE_URL (default
// clickhouse://localhost:19000). Skipped when ClickHouse is unreachable.

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"true-pms-online/service/tsdb/internal/config"
	"true-pms-online/service/tsdb/internal/store"
)

const testDB = "tsdb_test"

var (
	baseS = (time.Now().Unix() - 2*86400) / 3600 * 3600 // two days ago, on an hour boundary
	ip    = "10.163.193.127"
	h     http.Handler
)

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	s, err := config.LoadFrom("../../.env")
	if err != nil {
		fmt.Println("e2e: bad settings:", err)
		return 1
	}
	s.CHDatabase, s.Backend = testDB, "clickhouse"
	admin, err := store.OpenClickHouse(s, "default")
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err = admin.Ping(ctx)
		cancel()
	}
	if err != nil {
		fmt.Println("e2e: ClickHouse not reachable, end-to-end tests skipped:", err)
		h = nil
		return m.Run()
	}
	ctx := context.Background()
	_ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+testDB)
	if err := admin.Migrate(ctx, testDB, func(string) {}); err != nil {
		fmt.Println("e2e: migrate:", err)
		return 1
	}
	ch, err := store.OpenClickHouse(s, testDB)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	h = New(s, ch, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	loadFixture()
	code := m.Run()
	_ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+testDB)
	return code
}

func need(t *testing.T) {
	t.Helper()
	if h == nil {
		t.Skip("ClickHouse not reachable")
	}
}

type resp struct {
	code int
	body []byte
}

func (r resp) json(t *testing.T) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(r.body, &v); err != nil {
		t.Fatalf("bad json %q: %v", r.body, err)
	}
	return v
}

func do(method, target string, body io.Reader, hdr map[string]string) resp {
	req := httptest.NewRequest(method, target, body)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return resp{w.Code, w.Body.Bytes()}
}

func ingestBody(body string, params string) resp {
	return do("POST", "/api/ingest"+params, strings.NewReader(body), map[string]string{"Content-Type": "text/plain"})
}

func lines(metric, intf string, values []float64, extra string, stepS int64) []string {
	var out []string
	for i, v := range values {
		out = append(out, fmt.Sprintf("%s %d %s ip=%s intf=%s%s", metric, (baseS+int64(i)*stepS)*1000,
			strconv.FormatFloat(v, 'f', -1, 64), ip, intf, extra))
	}
	return out
}

func sub(metric string, kv ...any) map[string]any {
	q := map[string]any{"metric": metric, "aggregator": "sum", "downsample": "5m-sum-nan",
		"tags": map[string]any{"ip": ip, "intf": "2"}, "explicitTags": true}
	for i := 0; i < len(kv); i += 2 {
		k := kv[i].(string)
		if kv[i+1] == nil {
			delete(q, k)
		} else {
			q[k] = kv[i+1]
		}
	}
	return q
}

func postQuery(subs []map[string]any, top map[string]any) resp {
	body := map[string]any{"start": baseS, "end": baseS + 3599, "queries": subs}
	for k, v := range top {
		body[k] = v
	}
	b, _ := json.Marshal(body)
	return do("POST", "/api/query", bytes.NewReader(b), map[string]string{"Content-Type": "application/json"})
}

func results(t *testing.T, r resp) []map[string]any {
	t.Helper()
	if r.code != 200 {
		t.Fatalf("HTTP %d: %s", r.code, r.body)
	}
	var out []map[string]any
	if err := json.Unmarshal(r.body, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

var values = func() []float64 {
	v := make([]float64, 60)
	for i := range v {
		v[i] = float64(i)
	}
	return v
}()

func const60(x float64) []float64 {
	v := make([]float64, 60)
	for i := range v {
		v[i] = x
	}
	return v
}

func sums5m() map[string]any {
	out := map[string]any{}
	for b := 0; b < 12; b++ {
		s := 0
		for i := b * 5; i < b*5+5; i++ {
			s += i
		}
		out[strconv.FormatInt(baseS+int64(b)*300, 10)] = float64(s)
	}
	return out
}

var fixtureResp resp

func loadFixture() {
	var all []string
	all = append(all, lines("in_bw", "2", values, "", 60)...)
	all = append(all, lines("in_bw", "3", const60(100), "", 60)...)
	all = append(all, lines("in_bw", "2", const60(1000), " vlan=10", 60)...) // same ip/intf plus an extra key
	all = append(all, "# comment", "")
	fixtureResp = ingestBody(strings.Join(all, "\n"), "")
}

func TestFixtureIngest(t *testing.T) {
	need(t)
	if fixtureResp.code != 200 || string(fixtureResp.body) != `{"success":180,"failed":0,"errors":[]}` {
		t.Fatalf("%d %s", fixtureResp.code, fixtureResp.body)
	}
}

func TestHealth(t *testing.T) {
	need(t)
	r := do("GET", "/api/health", nil, nil)
	if r.code != 200 || string(r.body) != `{"status":"ok","backend":"clickhouse","storage":true,"clickhouse":true}` {
		t.Fatalf("%d %s", r.code, r.body)
	}
}

func TestQuery5mSumExplicit(t *testing.T) {
	need(t)
	res := results(t, postQuery([]map[string]any{sub("in_bw")}, nil))
	if len(res) != 1 {
		t.Fatal(res)
	}
	r := res[0]
	if r["metric"] != "in_bw" || !reflect.DeepEqual(r["tags"], map[string]any{"ip": ip, "intf": "2"}) ||
		len(r["aggregateTags"].([]any)) != 0 || !reflect.DeepEqual(r["dps"], sums5m()) {
		t.Fatal(r)
	}
	// key order and number format are part of the API
	raw := string(postQuery([]map[string]any{sub("in_bw")}, nil).body)
	if !strings.HasPrefix(raw, `[{"metric":"in_bw","tags":{"intf":"2","ip":"`+ip+`"},"aggregateTags":[],"dps":{"`+
		strconv.FormatInt(baseS, 10)+`":10.0,`) {
		t.Fatal(raw)
	}
}

func TestReingestIsIdempotent(t *testing.T) {
	need(t)
	if r := ingestBody(strings.Join(lines("in_bw", "2", values, "", 60), "\n"), ""); r.code != 200 {
		t.Fatal(r.code)
	}
	if res := results(t, postQuery([]map[string]any{sub("in_bw")}, nil)); !reflect.DeepEqual(res[0]["dps"], sums5m()) {
		t.Fatal(res)
	}
}

func TestOutOfOrderAndLateData(t *testing.T) {
	need(t)
	ordered := lines("ooo_a", "2", values, "", 60)
	shuffled := lines("ooo_b", "2", values, "", 60)
	rand.New(rand.NewSource(1)).Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
	ingestBody(strings.Join(ordered, "\n"), "")
	ingestBody(strings.Join(shuffled[30:], "\n"), "")
	ingestBody(strings.Join(shuffled[:30], "\n"), "")
	res := results(t, postQuery([]map[string]any{sub("ooo_a"), sub("ooo_b")}, nil))
	if len(res) != 2 || !reflect.DeepEqual(res[0]["dps"], sums5m()) || !reflect.DeepEqual(res[1]["dps"], sums5m()) {
		t.Fatal(res)
	}
}

func TestCorrectedValueWins(t *testing.T) {
	need(t)
	ingestBody(strings.Join(lines("fix", "2", []float64{1, 1}, "", 60), "\n"), "")
	time.Sleep(10 * time.Millisecond)
	ingestBody(fmt.Sprintf("fix %d 7 ip=%s intf=2", baseS*1000, ip), "")
	res := results(t, postQuery([]map[string]any{sub("fix", "downsample", "1m-sum")}, nil))
	want := map[string]any{strconv.FormatInt(baseS, 10): 7.0, strconv.FormatInt(baseS+60, 10): 1.0}
	if !reflect.DeepEqual(res[0]["dps"], want) {
		t.Fatal(res[0]["dps"])
	}
}

func TestExplicitTagsOffIncludesExtraKeys(t *testing.T) {
	need(t)
	res := results(t, postQuery([]map[string]any{sub("in_bw", "explicitTags", false)}, nil))
	if !reflect.DeepEqual(res[0]["aggregateTags"], []any{"vlan"}) || res[0]["dps"].(map[string]any)[strconv.FormatInt(baseS, 10)] != 5010.0 {
		t.Fatal(res)
	}
}

func TestWildcardGroupByAndNone(t *testing.T) {
	need(t)
	res := results(t, postQuery([]map[string]any{sub("in_bw", "tags", map[string]any{"ip": ip, "intf": "*"})}, nil))
	if len(res) != 2 || res[0]["tags"].(map[string]any)["intf"] != "2" || res[1]["tags"].(map[string]any)["intf"] != "3" ||
		res[1]["dps"].(map[string]any)[strconv.FormatInt(baseS, 10)] != 500.0 {
		t.Fatal(res)
	}
	res = results(t, postQuery([]map[string]any{sub("in_bw", "aggregator", "none", "explicitTags", false,
		"tags", map[string]any{"ip": ip, "intf": "*"})}, nil))
	if len(res) != 3 {
		t.Fatal(res)
	}
	for _, r := range res {
		if len(r["aggregateTags"].([]any)) != 0 {
			t.Fatal(r)
		}
	}
}

func TestCrossSeriesAggregators(t *testing.T) {
	need(t)
	first := func(agg string) float64 {
		q := map[string]any{"metric": "in_bw", "aggregator": agg, "downsample": "5m-sum-nan", "tags": map[string]any{"ip": ip},
			"explicitTags": true, "filters": []any{map[string]any{"type": "literal_or", "tagk": "intf", "filter": "2|3"}}}
		res := results(t, postQuery([]map[string]any{q}, nil))
		if len(res) != 1 || !reflect.DeepEqual(res[0]["aggregateTags"], []any{"intf"}) {
			t.Fatal(agg, res)
		}
		return res[0]["dps"].(map[string]any)[strconv.FormatInt(baseS, 10)].(float64)
	}
	want := map[string]float64{"sum": 510, "avg": 255, "min": 10, "max": 500, "count": 2, "dev": 245, "zimsum": 510, "mimmax": 500}
	for agg, w := range want {
		if got := first(agg); got != w {
			t.Errorf("%s: got %v want %v", agg, got, w)
		}
	}
}

func TestDownsampleFunctions(t *testing.T) {
	need(t)
	bucket0 := func(ds string) float64 {
		res := results(t, postQuery([]map[string]any{sub("in_bw", "downsample", ds)}, nil))
		return res[0]["dps"].(map[string]any)[strconv.FormatInt(baseS, 10)].(float64)
	}
	want := map[string]float64{"5m-avg": 2, "5m-min": 0, "5m-max": 4, "5m-count": 5, "5m-first": 0, "5m-last": 4, "0all-sum": 1770}
	for ds, w := range want {
		if got := bucket0(ds); got != w {
			t.Errorf("%s: got %v want %v", ds, got, w)
		}
	}
	if got := bucket0("1h-p50"); got < 29.4 || got > 29.6 {
		t.Errorf("p50: %v", got)
	}
}

func TestFillPolicies(t *testing.T) {
	need(t)
	end := baseS + 2*3600 - 1 // one hour beyond the data
	for fill, empty := range map[string]any{"nan": nil, "null": nil, "zero": 0.0} {
		res := results(t, postQuery([]map[string]any{sub("in_bw", "downsample", "1h-sum-"+fill)}, map[string]any{"end": end}))
		want := map[string]any{strconv.FormatInt(baseS, 10): 1770.0, strconv.FormatInt(baseS+3600, 10): empty}
		if !reflect.DeepEqual(res[0]["dps"], want) {
			t.Errorf("%s: %v", fill, res[0]["dps"])
		}
	}
	res := results(t, postQuery([]map[string]any{sub("in_bw", "downsample", "1h-sum")}, map[string]any{"end": end}))
	if len(res[0]["dps"].(map[string]any)) != 1 {
		t.Fatal(res[0]["dps"])
	}
}

func TestRawPointsAndOutputOptions(t *testing.T) {
	need(t)
	res := results(t, postQuery([]map[string]any{sub("in_bw", "downsample", nil)}, map[string]any{"end": baseS + 120}))
	want := map[string]any{strconv.FormatInt(baseS, 10): 0.0, strconv.FormatInt(baseS+60, 10): 1.0, strconv.FormatInt(baseS+120, 10): 2.0}
	if !reflect.DeepEqual(res[0]["dps"], want) {
		t.Fatal(res[0]["dps"])
	}
	res = results(t, postQuery([]map[string]any{sub("in_bw", "downsample", nil)},
		map[string]any{"end": baseS + 60, "msResolution": true, "arrays": true, "showQuery": true}))
	wantArr := []any{[]any{float64(baseS * 1000), 0.0}, []any{float64((baseS + 60) * 1000), 1.0}}
	q := res[0]["query"].(map[string]any)
	if !reflect.DeepEqual(res[0]["dps"], wantArr) || q["metric"] != "in_bw" || q["index"] != 0.0 {
		t.Fatal(res[0])
	}
	// Several sub-queries, even for the same metric: query.index tells their results apart.
	res = results(t, postQuery([]map[string]any{sub("nope"), sub("in_bw"), sub("in_bw", "downsample", "1h-max")},
		map[string]any{"showQuery": true}))
	if len(res) != 2 || res[0]["query"].(map[string]any)["index"] != 1.0 || res[1]["query"].(map[string]any)["index"] != 2.0 {
		t.Fatal(res)
	}
}

func TestRelativeTime(t *testing.T) {
	need(t)
	b, _ := json.Marshal(map[string]any{"start": "3d-ago", "queries": []any{sub("in_bw", "downsample", "1d-sum")}})
	res := results(t, do("POST", "/api/query", bytes.NewReader(b), nil))
	sum := 0.0
	for _, v := range res[0]["dps"].(map[string]any) {
		sum += v.(float64)
	}
	if sum != 1770 {
		t.Fatal(res)
	}
}

func TestGetMatchesPost(t *testing.T) {
	need(t)
	m := fmt.Sprintf("sum:5m-sum-nan:explicit_tags:in_bw{ip=%s,intf=2}", ip)
	q := url.Values{"start": {strconv.FormatInt(baseS, 10)}, "end": {strconv.FormatInt(baseS+3599, 10)}, "m": {m}}
	get := do("GET", "/api/query?"+q.Encode(), nil, nil)
	post := postQuery([]map[string]any{sub("in_bw")}, nil)
	if get.code != 200 || string(get.body) != string(post.body) {
		t.Fatalf("%d\n%s\n%s", get.code, get.body, post.body)
	}
	q["m"] = []string{m, fmt.Sprintf("sum:5m-sum:in_bw{ip=%s,intf=literal_or(3)}", ip)}
	res := results(t, do("GET", "/api/query?"+q.Encode(), nil, nil))
	if len(res) != 2 || res[0]["tags"].(map[string]any)["intf"] != "2" || res[1]["tags"].(map[string]any)["intf"] != "3" {
		t.Fatal(res)
	}
}

func TestFiltersJSON(t *testing.T) {
	need(t)
	body := map[string]any{"start": baseS, "end": baseS + 3599, "queries": []any{map[string]any{
		"metric": "in_bw", "aggregator": "sum", "downsample": "1h-count",
		"filters": []any{map[string]any{"type": "regexp", "tagk": "intf", "filter": "^[23]$", "groupBy": true},
			map[string]any{"type": "not_literal_or", "tagk": "ip", "filter": "1.1.1.1"}}}}}
	b, _ := json.Marshal(body)
	res := results(t, do("POST", "/api/query", bytes.NewReader(b), nil))
	if len(res) != 2 || res[0]["tags"].(map[string]any)["intf"] != "2" || !reflect.DeepEqual(res[0]["aggregateTags"], []any{"vlan"}) {
		t.Fatal(res)
	}
}

func TestUnknownMetricIsEmpty(t *testing.T) {
	need(t)
	if r := postQuery([]map[string]any{sub("no_such_metric")}, nil); r.code != 200 || string(r.body) != "[]" {
		t.Fatal(r.code, string(r.body))
	}
}

func TestQueryErrors(t *testing.T) {
	need(t)
	cases := []struct {
		k   string
		v   any
		msg string
	}{{"rate", true, "rate"}, {"aggregator", "median", "aggregator"}, {"downsample", "1n-sum", "not supported"},
		{"metric", "bad metric", "metric"}}
	for _, c := range cases {
		r := postQuery([]map[string]any{sub("in_bw", c.k, c.v)}, nil)
		var e struct{ Error struct{ Message string } }
		_ = json.Unmarshal(r.body, &e)
		if r.code != 400 || !strings.Contains(e.Error.Message, c.msg) {
			t.Errorf("%s: %d %s", c.k, r.code, r.body)
		}
	}
}

func TestBadLinesReportedGoodLinesKept(t *testing.T) {
	need(t)
	body := strings.Join([]string{
		fmt.Sprintf("partial %d 1 ip=%s intf=9", baseS*1000, ip),
		fmt.Sprintf("partial %d abc ip=%s intf=9", baseS*1000, ip),
		fmt.Sprintf("partial %d 1", baseS*1000),
		fmt.Sprintf("partial %d 1 ip=%s intf=9", (time.Now().Unix()+86400)*1000, ip),
	}, "\n")
	r := ingestBody(body, "")
	var j struct {
		Success, Failed int
		Errors          []struct {
			Line  int
			Error string
		}
	}
	_ = json.Unmarshal(r.body, &j)
	if r.code != 400 || j.Success != 1 || j.Failed != 3 || len(j.Errors) != 3 || j.Errors[0].Line != 2 ||
		j.Errors[1].Line != 3 || j.Errors[2].Line != 4 || !strings.Contains(j.Errors[2].Error, "future") {
		t.Fatal(r.code, string(r.body))
	}
	if r := ingestBody(body, "?details=false"); string(r.body) != `{"success":1,"failed":3}` {
		t.Fatal(string(r.body))
	}
}

func gz(b []byte) []byte {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	_, _ = w.Write(b)
	_ = w.Close()
	return buf.Bytes()
}

func multipartBody(name string, content []byte) (io.Reader, string) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", name)
	_, _ = fw.Write(content)
	_ = mw.Close()
	return &buf, mw.FormDataContentType()
}

func TestGzipBodyAndMultipartUpload(t *testing.T) {
	need(t)
	body := []byte(strings.Join(lines("gz", "2", values, "", 60), "\n") + "\n")
	success := func(r resp) float64 { return r.json(t).(map[string]any)["success"].(float64) }
	if r := do("POST", "/api/ingest", bytes.NewReader(gz(body)), map[string]string{"Content-Encoding": "gzip"}); success(r) != 60 {
		t.Fatal(string(r.body))
	}
	mb, ct := multipartBody("x.tsdb.gz", append(gz(body), gz(body)...)) // two concatenated gzip members
	if r := do("POST", "/api/ingest", mb, map[string]string{"Content-Type": ct}); r.code != 200 || success(r) != 120 {
		t.Fatal(string(r.body))
	}
	mb, ct = multipartBody("x.tsdb", body)
	if r := do("POST", "/api/ingest", mb, map[string]string{"Content-Type": ct}); success(r) != 60 {
		t.Fatal(string(r.body))
	}
	if res := results(t, postQuery([]map[string]any{sub("gz")}, nil)); !reflect.DeepEqual(res[0]["dps"], sums5m()) {
		t.Fatal(res) // still deduplicated
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("other", "x")
	_ = mw.Close()
	if r := do("POST", "/api/ingest", &buf, map[string]string{"Content-Type": mw.FormDataContentType()}); r.code != 400 {
		t.Fatal(r.code, string(r.body))
	}
}

func TestUnicodeTagsRoundTrip(t *testing.T) {
	need(t)
	if r := ingestBody(fmt.Sprintf("thai %d 5 site=กรุงเทพ", baseS*1000), ""); r.code != 200 {
		t.Fatal(string(r.body))
	}
	q := map[string]any{"metric": "thai", "aggregator": "sum", "downsample": "1h-sum", "tags": map[string]any{"site": "กรุงเทพ"}}
	res := results(t, postQuery([]map[string]any{q}, nil))
	if !reflect.DeepEqual(res[0]["tags"], map[string]any{"site": "กรุงเทพ"}) {
		t.Fatal(res)
	}
}

func TestSuggest(t *testing.T) {
	need(t)
	get := func(q string) resp { return do("GET", "/api/suggest?"+q, nil, nil) }
	if !strings.Contains(string(get("type=metrics&q=in_").body), `"in_bw"`) {
		t.Error("metrics")
	}
	if r := get("type=tagk&metric=in_bw"); string(r.body) != `["intf","ip","vlan"]` {
		t.Error(string(r.body))
	}
	if r := get("type=tagv&metric=in_bw&tagk=intf"); string(r.body) != `["2","3"]` {
		t.Error(string(r.body))
	}
	if r := get("type=tagv&tagk=ip&q=10.163&max=1"); string(r.body) != `["`+ip+`"]` {
		t.Error(string(r.body))
	}
	if r := get("type=bogus"); r.code != 400 {
		t.Error(r.code)
	}
	// values with quotes and backslashes are bound parameters, not SQL
	if r := get(url.Values{"type": {"tagv"}, "tagk": {`ip'\`}, "q": {`'); DROP TABLE x; --`}}.Encode()); r.code != 200 || string(r.body) != "[]" {
		t.Error(r.code, string(r.body))
	}
}

func TestStats(t *testing.T) {
	need(t)
	var j struct {
		Backend, Database string
		Rows              int64
		DiskBytes         int64 `json:"disk_bytes"`
		Days, Series      int
		Metrics           []struct {
			Metric  string
			Series  int
			TagKeys []string `json:"tag_keys"`
			LastTs  *int64   `json:"last_ts"`
		}
	}
	r := do("GET", "/api/stats", nil, nil)
	if err := json.Unmarshal(r.body, &j); err != nil {
		t.Fatal(err, string(r.body))
	}
	if j.Backend != "clickhouse" || j.Database != testDB || j.Rows <= 0 || j.DiskBytes <= 0 || j.Days < 1 || j.Series < 3 {
		t.Fatal(string(r.body))
	}
	for _, m := range j.Metrics {
		if m.Metric == "in_bw" && (m.Series != 3 || !reflect.DeepEqual(m.TagKeys, []string{"intf", "ip", "vlan"})) {
			t.Fatal(m)
		}
	}
}

func TestManySeriesInOneQuery(t *testing.T) {
	need(t)
	var b []string
	for i := 0; i < 6000; i++ {
		b = append(b, fmt.Sprintf("wide %d 1 ip=10.9.%d.%d intf=1", baseS*1000, i/250, i%250))
	}
	if r := ingestBody(strings.Join(b, "\n"), ""); r.json(t).(map[string]any)["success"] != 6000.0 {
		t.Fatal(string(r.body))
	}
	res := results(t, postQuery([]map[string]any{{"metric": "wide", "aggregator": "sum", "downsample": "1h-sum"}}, nil))
	if !reflect.DeepEqual(res[0]["dps"], map[string]any{strconv.FormatInt(baseS, 10): 6000.0}) {
		t.Fatal(res)
	}
	res = results(t, postQuery([]map[string]any{{"metric": "wide", "aggregator": "sum", "downsample": "1h-sum-zero",
		"tags": map[string]any{"ip": "*"}}}, nil))
	if len(res) != 6000 {
		t.Fatal(len(res))
	}
}

func TestRoutingAndAuth(t *testing.T) {
	need(t)
	if r := do("GET", "/nope", nil, nil); r.code != 404 || string(r.body) != `{"detail":"Not Found"}` {
		t.Error(r.code, string(r.body))
	}
	if r := do("DELETE", "/api/query", nil, nil); r.code != 405 {
		t.Error(r.code)
	}
	srv := h.(*Server)
	srv.S.APIKey = "secret"
	defer func() { srv.S.APIKey = "" }()
	if r := do("GET", "/api/suggest?type=metrics", nil, nil); r.code != 401 || string(r.body) != `{"detail":"missing or invalid X-API-Key"}` {
		t.Error(r.code, string(r.body))
	}
	if r := do("GET", "/api/suggest?type=metrics", nil, map[string]string{"X-API-Key": "secret"}); r.code != 200 {
		t.Error(r.code)
	}
	if r := do("GET", "/api/health", nil, nil); r.code != 200 {
		t.Error("health needs no key", r.code)
	}
}
