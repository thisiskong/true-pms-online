package store

import (
	"strings"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"true-pms-online/service/tsdb/internal/query"
)

func values(args []any) []any {
	out := make([]any, len(args))
	for i, a := range args {
		out[i] = a.(driver.NamedValue).Value
	}
	return out
}

func hasValue(args []any, want any) bool {
	for _, v := range values(args) {
		if s, ok := v.([]string); ok {
			if w, ok := want.([]string); ok && strings.Join(s, "\x00") == strings.Join(w, "\x00") {
				return true
			}
		} else if v == want {
			return true
		}
	}
	return false
}

func tags(kv ...string) query.Tags {
	var t query.Tags
	for i := 0; i < len(kv); i += 2 {
		t.Set(kv[i], kv[i+1])
	}
	return t
}

func TestWildcardToLike(t *testing.T) {
	if wildcardToLike("ab*") != "ab%" || wildcardToLike("a_b%*") != `a\_b\%%` {
		t.Error(wildcardToLike("a_b%*"))
	}
}

func TestResolveSQLExplicit(t *testing.T) {
	sql, args := resolveSQL("tsdb", "in_bw", query.TagsToFilters(tags("ip", "10.0.0.1", "intf", "2")), true, 100)
	for _, want := range []string{"HAVING uniqExact(tag_key) = 2", "length(tags) = 2", "LIMIT 101", "FROM tsdb.series_tag"} {
		if !strings.Contains(sql, want) {
			t.Errorf("missing %q in %s", want, sql)
		}
	}
	if strings.Contains(sql, "10.0.0.1") { // values are bound, never inlined
		t.Error(sql)
	}
	if !hasValue(args, []string{"10.0.0.1"}) || !hasValue(args, []string{"2"}) || !hasValue(args, "in_bw") {
		t.Error(values(args))
	}
}

func TestResolveSQLNotLiteralOrAndWildcard(t *testing.T) {
	fs := []query.TagFilter{{Tagk: "intf", Type: "wildcard", Filter: "*", GroupBy: true},
		{Tagk: "ip", Type: "not_literal_or", Filter: "1|2"}}
	sql, args := resolveSQL("tsdb", "m", fs, false, 10)
	if !strings.Contains(sql, "NOT has(") || strings.Contains(sql, "length(tags)") || strings.Contains(sql, "LIKE") {
		t.Error(sql)
	}
	if !hasValue(args, []string{"1", "2"}) {
		t.Error(values(args))
	}
}

func TestPointsSQLShapes(t *testing.T) {
	sql, _ := pointsSQL("tsdb", "m", true, 0, 10, &query.Downsample{IntervalS: 300, Func: "p95", Fill: "nan"}, "sum", true, 5)
	for _, want := range []string{"argMax(value, ingested_at)", "quantile(0.95)(v)", "JOIN _sel", "LIMIT 6", "* 300000"} {
		if !strings.Contains(sql, want) {
			t.Errorf("missing %q in %s", want, sql)
		}
	}
	sql, _ = pointsSQL("tsdb", "m", false, 0, 10, nil, "none", false, 5)
	if strings.Contains(sql, "argMax(value, ingested_at)") || strings.Contains(sql, "JOIN _sel") || !strings.Contains(sql, "FROM _sel") {
		t.Error(sql)
	}
	sql, _ = pointsSQL("tsdb", "m", false, 0, 10, &query.Downsample{IntervalS: 0, Func: "last", Fill: "none"}, "none", true, 5)
	if !strings.Contains(sql, "toInt64({p1:Int64}) AS bucket") || !strings.Contains(sql, "argMax(v, ts)") {
		t.Error(sql)
	}
}

func TestStatements(t *testing.T) {
	sts := Statements("-- comment\nCREATE DATABASE IF NOT EXISTS tsdb;\nCREATE TABLE IF NOT EXISTS tsdb.points (x Int8);\n", "tsdb_x")
	if len(sts) != 2 || sts[0] != "CREATE DATABASE IF NOT EXISTS tsdb_x" || sts[1] != "CREATE TABLE IF NOT EXISTS tsdb_x.points (x Int8)" {
		t.Fatal(sts)
	}
}
