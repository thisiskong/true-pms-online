package query

import (
	"encoding/json"
	"strings"
	"testing"

	"true-pms-online/service/tsdb/internal/jsonw"
)

const now = int64(1_795_626_000_000)

func num(s string) TimeVal { return TimeVal{Set: true, Num: json.Number(s)} }
func str(s string) TimeVal { return TimeVal{Set: true, Str: s, IsStr: true} }

func TestParseTime(t *testing.T) {
	cases := []struct {
		v    TimeVal
		want int64
	}{
		{num("1764090000"), 1764090000000},
		{num("1764090000123"), 1764090000123},
		{num("1764090000.9"), 1764090000000},
		{str("1764090000"), 1764090000000},
		{str("now"), now},
		{TimeVal{}, now},
		{str("1h-ago"), now - 3_600_000},
		{str("7d-ago"), now - 7*86_400_000},
		{str("30s-ago"), now - 30_000},
		{str(" 2m-ago "), now - 120_000},
	}
	for _, c := range cases {
		got, err := ParseTime(c.v, now, "start")
		if err != nil || got != c.want {
			t.Errorf("%+v: got %d, %v; want %d", c.v, got, err, c.want)
		}
	}
	for _, v := range []TimeVal{str("yesterday"), str("1x-ago"), num("-5"), str("12.5")} {
		if _, err := ParseTime(v, now, "start"); err == nil {
			t.Errorf("%+v accepted", v)
		}
	}
	_, err := ParseTime(str("yesterday"), now, "start")
	if err.Error() != "invalid start: 'yesterday' (use epoch seconds/ms, 'now' or e.g. '1h-ago')" {
		t.Error(err)
	}
}

func sp(s string) *string { return &s }

func TestParseDownsample(t *testing.T) {
	ok := map[string]Downsample{
		"5m-sum-nan": {300, "sum", "nan"}, "5m-avg": {300, "avg", "none"}, "1h-max-zero": {3600, "max", "zero"},
		"30s-count-null": {30, "count", "null"}, "1w-last": {604800, "last", "none"}, "0all-sum": {0, "sum", "none"},
		"1d-p95": {86400, "p95", "none"},
	}
	for spec, want := range ok {
		got, err := ParseDownsample(sp(spec))
		if err != nil || *got != want {
			t.Errorf("%s: %+v %v", spec, got, err)
		}
	}
	bad := map[string]string{
		"5m": "invalid downsample", "5x-sum": "invalid downsample unit", "1n-sum": "not supported",
		"1dc-sum": "not supported", "100ms-sum": "not supported", "5m-median": "unsupported downsample function",
		"5m-sum-linear": "unsupported fill", "0m-sum": "> 0", "5all-sum": "0all",
	}
	for spec, msg := range bad {
		if _, err := ParseDownsample(sp(spec)); err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%s: got %v, want %q", spec, err, msg)
		}
	}
	if ds, err := ParseDownsample(nil); ds != nil || err != nil {
		t.Error("nil spec")
	}
}

func TestPercentileAndAggregators(t *testing.T) {
	if Percentile("p50") != 0.5 || Percentile("p99") != 0.99 || Percentile("p999") != 0.999 {
		t.Error("percentile")
	}
	if CheckAggregator("zimsum") != nil {
		t.Error("zimsum")
	}
	err := CheckAggregator("median")
	if err == nil || err.Error() != "unsupported aggregator 'median'; supported: avg, count, dev, max, mimmax, mimmin, min, none, sum, zimsum" {
		t.Error(err)
	}
}

func TestTagsAndFilters(t *testing.T) {
	var tags Tags
	for _, kv := range [][2]string{{"ip", "10.0.0.1"}, {"intf", "*"}, {"vlan", "1|2"}, {"host", "ab*"}} {
		tags.Set(kv[0], kv[1])
	}
	fs := TagsToFilters(tags)
	want := []TagFilter{{"ip", "literal_or", "10.0.0.1", true}, {"intf", "wildcard", "*", true},
		{"vlan", "literal_or", "1|2", true}, {"host", "wildcard", "ab*", true}}
	for i := range want {
		if fs[i] != want[i] {
			t.Errorf("%d: %+v", i, fs[i])
		}
	}
	if err := CheckFilter(TagFilter{"a", "iliteral_or", "x", false}); err == nil || !strings.Contains(err.Error(), "unsupported filter type") {
		t.Error(err)
	}
	if err := CheckFilter(TagFilter{"a b", "literal_or", "x", false}); err == nil || !strings.Contains(err.Error(), "invalid tag key") {
		t.Error(err)
	}
	if err := CheckFilter(TagFilter{"a", "regexp", "(", false}); err == nil || !strings.Contains(err.Error(), "invalid regexp") {
		t.Error(err)
	}
}

func TestValidateExplicitWithoutTags(t *testing.T) {
	_, err := Validate(&SubQueryIn{Metric: "m", Aggregator: "sum", ExplicitTags: true})
	if err == nil || !strings.Contains(err.Error(), "explicitTags") {
		t.Error(err)
	}
}

func TestSQLOrServiceAggregation(t *testing.T) {
	if !AggregateInSQL("sum", &Downsample{300, "sum", "nan"}) || !AggregateInSQL("dev", nil) {
		t.Error("sql")
	}
	if AggregateInSQL("sum", &Downsample{300, "sum", "zero"}) || AggregateInSQL("zimsum", &Downsample{300, "sum", "nan"}) ||
		AggregateInSQL("none", nil) {
		t.Error("service-side path")
	}
}

func TestFillBuckets(t *testing.T) {
	ds := &Downsample{300, "sum", "nan"}
	b := FillBuckets(ds, 1_000_000, 2_000_000)
	if b[0] != 900_000 || b[len(b)-1] != 1_800_000 || int64(len(b)) != BucketCount(ds, 1_000_000, 2_000_000) {
		t.Error(b)
	}
	if FillBuckets(&Downsample{300, "sum", "none"}, 0, 10) != nil {
		t.Error("none fill")
	}
	if b := FillBuckets(&Downsample{0, "sum", "zero"}, 123, 999); len(b) != 1 || b[0] != 123 {
		t.Error(b)
	}
}

func TestGroupsAndAggregateTags(t *testing.T) {
	series := []Series{{1, map[string]string{"ip": "a", "intf": "1"}}, {2, map[string]string{"ip": "a", "intf": "2"}},
		{3, map[string]string{"ip": "b", "intf": "1"}}}
	gs := MakeGroups(series, []string{"ip"}, "sum")
	if len(gs) != 2 || gs[0].Key[0] != "a" || gs[1].Key[0] != "b" {
		t.Fatal(gs)
	}
	tags, agg := GroupTags(gs[0])
	if string(jsonw.Marshal(tags)) != `{"ip":"a"}` || len(agg) != 1 || agg[0] != "intf" {
		t.Error(tags, agg)
	}
	tags, agg = GroupTags(gs[1])
	if string(jsonw.Marshal(tags)) != `{"intf":"1","ip":"b"}` || len(agg) != 0 {
		t.Error(tags, agg)
	}
	if len(MakeGroups(series, []string{"ip"}, "none")) != 3 {
		t.Error("none")
	}
}

func TestAggregateInServiceFillPolicies(t *testing.T) {
	g := &Group{Key: []string{"x"}, Series: []Series{{ID: 1}, {ID: 2}}}
	per := map[uint64]map[int64]float64{1: {0: 1, 300_000: 2}, 2: {0: 10}}
	nan := &Downsample{300, "sum", "nan"}
	buckets := FillBuckets(nan, 0, 600_000)
	enc := func(m map[int64]value, ds *Downsample, b []int64) string {
		return string(jsonw.Marshal(FormatDPS(m, b, ds, true, false)))
	}
	if got := enc(AggregateInService(g, per, "zimsum", nan, buckets), nan, buckets); got != `{"0":11.0,"300000":2.0,"600000":0.0}` {
		t.Error(got)
	}
	if got := enc(AggregateInService(g, per, "mimmin", nan, buckets), nan, buckets); got != `{"0":1.0,"300000":2.0,"600000":null}` {
		t.Error(got)
	}
	zero := &Downsample{300, "sum", "zero"}
	if got := enc(AggregateInService(g, per, "avg", zero, buckets), zero, buckets); got != `{"0":5.5,"300000":1.0,"600000":0.0}` {
		t.Error(got)
	}
	if got := enc(AggregateInService(g, per, "sum", nil, nil), nil, nil); got != `{"0":11.0,"300000":2.0}` {
		t.Error(got)
	}
}

func TestFormatDPS(t *testing.T) {
	dps := map[int64]value{1_000_000: {v: 1}, 1_300_000: {null: true}}
	if got := string(jsonw.Marshal(FormatDPS(dps, nil, nil, false, false))); got != `{"1000":1.0,"1300":null}` {
		t.Error(got)
	}
	if got := string(jsonw.Marshal(FormatDPS(dps, nil, nil, true, true))); got != `[[1000000,1.0],[1300000,null]]` {
		t.Error(got)
	}
}

func TestParseM(t *testing.T) {
	q, err := ParseM("avg:1h-max-nan:explicit_tags:in_bw{ip=10.163.193.127,intf=2}")
	if err != nil || q.Aggregator != "avg" || *q.Downsample != "1h-max-nan" || !q.ExplicitTags || q.Metric != "in_bw" {
		t.Fatal(q, err)
	}
	if got := string(jsonw.Marshal(q.Tags.Obj())); got != `{"ip":"10.163.193.127","intf":"2"}` || len(q.Filters) != 0 {
		t.Error(got)
	}
	q, _ = ParseM("sum:in_bw")
	if q.Metric != "in_bw" || q.Downsample != nil || len(q.Tags.Keys) != 0 {
		t.Error(q)
	}
	q, err = ParseM(`sum:5m-avg:in_bw{intf=literal_or(1|2),ip=regexp(^10\.1{2}),x=*}{host=ab*}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(jsonw.Marshal(q.Tags.Obj())); got != `{"x":"*"}` {
		t.Error(got)
	}
	want := []FilterIn{{"literal_or", "intf", "1|2", true}, {"regexp", "ip", `^10\.1{2}`, true}, {"wildcard", "host", "ab*", false}}
	for i := range want {
		if q.Filters[i] != want[i] {
			t.Errorf("%d: %+v", i, q.Filters[i])
		}
	}
	if q, _ := ParseM("sum:rate:in_octets"); !q.Rate {
		t.Error("rate")
	}
	for _, bad := range []string{"in_bw", "sum:", "sum:bogus:in_bw", "sum:in_bw{ip}"} {
		if _, err := ParseM(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestDecodeQuery(t *testing.T) {
	req, err := DecodeQuery([]byte(`{"start":"1h-ago","queries":[{"metric":"in_bw","aggregator":"sum",
		"tags":{"ip":"1","intf":"2","ip":"3"},"explicitTags":"yes","filters":[{"type":"regexp","tagk":"x","filter":"^a"}],
		"rateOptions":{"counter": true}}],"showQuery":1,"dedup":false}`))
	if err != nil {
		t.Fatal(err)
	}
	q := req.Queries[0]
	// duplicate key: value replaced, first position kept (Python dict)
	if got := string(jsonw.Marshal(q.Tags.Obj())); got != `{"ip":"3","intf":"2"}` {
		t.Error(got)
	}
	if !q.ExplicitTags || !req.ShowQuery || req.Dedup || q.Filters[0].GroupBy {
		t.Error(req)
	}
	want := `{"metric":"in_bw","aggregator":"sum","downsample":null,"tags":{"ip":"3","intf":"2"},` +
		`"filters":[{"type":"regexp","tagk":"x","filter":"^a","groupBy":false}],"explicitTags":true,"rate":false,` +
		`"rateOptions":{"counter":true}}`
	if got := string(jsonw.Marshal(q.Dump())); got != want {
		t.Errorf("dump:\n%s\n%s", got, want)
	}
	errs := map[string]string{
		`{"queries":[]}`:                         "invalid request: start: Field required",
		`{"start":1,"queries":[]}`:               "invalid request: queries: List should have at least 1 item after validation, not 0",
		`{"start":1,"queries":[{"metric":1}]}`:   "invalid request: queries.0.metric: Input should be a valid string",
		`{"start":1,"queries":[{"metric":"m"}]}`: "invalid request: queries.0.aggregator: Field required",
		`{"start":1,"queries":[{"metric":"m","aggregator":"sum","tags":{"a":1}}]}`:         "invalid request: queries.0.tags.a: Input should be a valid string",
		`{"start":1,"queries":[{"metric":"m","aggregator":"sum","explicitTags":"maybe"}]}`: "invalid request: queries.0.explicitTags: Input should be a valid boolean, unable to interpret input",
		`[1]`: "invalid request: : Input should be an object",
	}
	for body, msg := range errs {
		if _, err := DecodeQuery([]byte(body)); err == nil || err.Error() != msg {
			t.Errorf("%s:\n got  %v\n want %s", body, err, msg)
		}
	}
	if _, err := DecodeQuery([]byte(`{"start":`)); err == nil || !strings.HasPrefix(err.Error(), "invalid request: : Invalid JSON") {
		t.Error(err)
	}
}

func TestFloatFormatLikeOrjson(t *testing.T) {
	cases := map[float64]string{0: "0.0", 1: "1.0", 81234567: "81234567.0", 0.1: "0.1", 2.5: "2.5", -3.25: "-3.25",
		1e16: "1e+16", 1e15: "1000000000000000.0", 1.5e16: "1.5e+16", 1e-7: "1e-7", 0.0001: "0.0001", 0.00012: "0.00012",
		1.5e-5: "0.000015", 123456.789: "123456.789", 29.5: "29.5"}
	for f, want := range cases {
		if got := string(jsonw.AppendFloat(nil, f)); got != want {
			t.Errorf("%v: got %s want %s", f, got, want)
		}
	}
}
