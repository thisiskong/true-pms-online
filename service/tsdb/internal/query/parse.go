package query

import (
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"true-pms-online/service/tsdb/internal/ingest"
	"true-pms-online/service/tsdb/internal/jsonw"
)

// Error is an invalid query, reported as HTTP 400.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func qerr(msg string) error { return &Error{msg} }

// ---- time -----------------------------------------------------------------------------------

var unitMs = map[string]int64{"ms": 1, "s": 1000, "m": 60_000, "h": 3_600_000, "d": 86_400_000,
	"w": 7 * 86_400_000, "n": 30 * 86_400_000, "y": 365 * 86_400_000}

var relativeRE = regexp.MustCompile(`^(\d+)(ms|s|m|h|d|w|n|y)-ago$`)

func NowMs() int64 { return time.Now().UnixMilli() }

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ParseTime: epoch seconds or ms (number or numeric string), "now", or "<n><unit>-ago". Returns ms.
func ParseTime(v TimeVal, now int64, name string) (int64, error) {
	if !v.Set {
		return now, nil
	}
	var n int64
	if v.IsStr {
		s := strings.TrimSpace(v.Str)
		if s == "now" {
			return now, nil
		}
		if m := relativeRE.FindStringSubmatch(s); m != nil {
			k, err := strconv.ParseInt(m[1], 10, 64)
			if err != nil || k > math.MaxInt64/unitMs[m[2]] {
				return 0, qerr("invalid " + name + ": " + jsonw.Repr(v.Str))
			}
			return now - k*unitMs[m[2]], nil
		}
		if !allDigits(s) {
			return 0, qerr("invalid " + name + ": " + jsonw.Repr(v.Str) + " (use epoch seconds/ms, 'now' or e.g. '1h-ago')")
		}
		k, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, qerr("invalid " + name + ": " + jsonw.Repr(v.Str))
		}
		n = k
	} else {
		lit := string(v.Num)
		if k, err := strconv.ParseInt(lit, 10, 64); err == nil {
			n = k
		} else {
			f, err := strconv.ParseFloat(lit, 64)
			if err != nil || math.IsNaN(f) || math.Abs(f) > 9e15 {
				return 0, qerr("invalid " + name + ": " + lit)
			}
			n = int64(f) // Python int(): truncates toward zero
		}
		if n < 0 {
			return 0, qerr("invalid " + name + ": " + lit)
		}
	}
	if n < 0 {
		return 0, qerr("invalid " + name + ": " + jsonw.Repr(v.Str))
	}
	if n > ingest.MsThreshold {
		return n, nil
	}
	return n * 1000, nil
}

// ---- downsample -----------------------------------------------------------------------------

var fills = map[string]bool{"none": true, "nan": true, "null": true, "zero": true}
var dsFuncs = map[string]bool{"avg": true, "sum": true, "min": true, "max": true, "count": true,
	"first": true, "last": true, "dev": true}
var pctRE = regexp.MustCompile(`^p(\d{2,3})$`)
var dsRE = regexp.MustCompile(`^(\d+)([a-z]+)-([a-z0-9]+)(?:-([a-z]+))?$`)
var dsUnitsS = map[string]int64{"s": 1, "m": 60, "h": 3600, "d": 86400, "w": 7 * 86400}

type Downsample struct {
	IntervalS int64 // 0 means "0all": one bucket for the whole range
	Func      string
	Fill      string
}

func ParseDownsample(spec *string) (*Downsample, error) {
	if spec == nil || *spec == "" {
		return nil, nil
	}
	m := dsRE.FindStringSubmatch(strings.TrimSpace(*spec))
	if m == nil {
		return nil, qerr("invalid downsample " + jsonw.Repr(*spec) + ", expected e.g. '5m-avg' or '1h-sum-zero'")
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return nil, qerr("invalid downsample " + jsonw.Repr(*spec) + ", expected e.g. '5m-avg' or '1h-sum-zero'")
	}
	unit, fn, fill := m[2], m[3], m[4]
	if fill == "" {
		fill = "none"
	}
	var interval int64
	switch {
	case unit == "all":
		if n != 0 {
			return nil, qerr("invalid downsample " + jsonw.Repr(*spec) + ": use '0all-<func>'")
		}
	case dsUnitsS[unit] > 0:
		if n <= 0 {
			return nil, qerr("invalid downsample " + jsonw.Repr(*spec) + ": interval must be > 0")
		}
		if n > math.MaxInt64/1000/dsUnitsS[unit] {
			return nil, qerr("invalid downsample " + jsonw.Repr(*spec) + ": interval is too large")
		}
		interval = n * dsUnitsS[unit]
	case unit == "ms" || unit == "n" || unit == "y" || strings.HasSuffix(unit, "c"):
		return nil, qerr("downsample unit " + jsonw.Repr(unit) + " is not supported (use s, m, h, d, w or 0all)")
	default:
		return nil, qerr("invalid downsample unit " + jsonw.Repr(unit))
	}
	if !dsFuncs[fn] && !pctRE.MatchString(fn) {
		return nil, qerr("unsupported downsample function " + jsonw.Repr(fn))
	}
	if !fills[fill] {
		return nil, qerr("unsupported fill policy " + jsonw.Repr(fill) + " (use none, nan, null or zero)")
	}
	return &Downsample{IntervalS: interval, Func: fn, Fill: fill}, nil
}

// Percentile: "p95" -> 0.95, "p999" -> 0.999.
func Percentile(fn string) float64 {
	d := pctRE.FindStringSubmatch(fn)[1]
	n, _ := strconv.Atoi(d)
	return float64(n) / math.Pow(10, float64(len(d)))
}

// ---- aggregators ----------------------------------------------------------------------------

var aggregators = []string{"avg", "count", "dev", "max", "mimmax", "mimmin", "min", "none", "sum", "zimsum"}

func CheckAggregator(a string) error {
	i := sort.SearchStrings(aggregators, a)
	if i < len(aggregators) && aggregators[i] == a {
		return nil
	}
	return qerr("unsupported aggregator " + jsonw.Repr(a) + "; supported: " + strings.Join(aggregators, ", "))
}

// ---- tag filters ----------------------------------------------------------------------------

var filterTypes = []string{"literal_or", "not_literal_or", "regexp", "wildcard"}

type TagFilter struct {
	Tagk    string
	Type    string // literal_or | wildcard | regexp | not_literal_or
	Filter  string
	GroupBy bool
}

func (f TagFilter) Values() []string { return strings.Split(f.Filter, "|") }

// TagsToFilters: OpenTSDB 2.2+ semantics for the `tags` map: every entry is a group-by filter.
func TagsToFilters(t Tags) []TagFilter {
	out := make([]TagFilter, 0, len(t.Keys))
	for i, k := range t.Keys {
		v := t.Vals[i]
		if strings.Contains(v, "*") {
			out = append(out, TagFilter{k, "wildcard", v, true})
		} else {
			out = append(out, TagFilter{k, "literal_or", v, true})
		}
	}
	return out
}

func CheckFilter(f TagFilter) error {
	if !contains(filterTypes, f.Type) {
		return qerr("unsupported filter type " + jsonw.Repr(f.Type) + "; supported: " + strings.Join(filterTypes, ", "))
	}
	if !ingest.ValidName(f.Tagk) {
		return qerr("invalid tag key " + jsonw.Repr(f.Tagk))
	}
	if f.Filter == "" {
		return qerr("empty filter for tag key " + jsonw.Repr(f.Tagk))
	}
	if f.Type == "literal_or" || f.Type == "not_literal_or" {
		for _, v := range f.Values() {
			if v == "" {
				return qerr("empty value in filter " + jsonw.Repr(f.Filter))
			}
		}
	}
	if f.Type == "regexp" {
		// ClickHouse match() uses RE2, as Go does: what passes here, runs there.
		if _, err := regexp.Compile(f.Filter); err != nil {
			return qerr("invalid regexp " + jsonw.Repr(f.Filter) + ": " + err.Error())
		}
	}
	return nil
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
