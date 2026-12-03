package store

import (
	"strconv"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"

	"true-pms-online/service/tsdb/internal/query"
)

// params collects bound query parameters and returns their {name:Type} placeholders. Values are
// sent as native query parameters, never spliced into the SQL text.
type params struct {
	args []any
}

func (p *params) add(v any, chType string) string {
	name := "p" + strconv.Itoa(len(p.args))
	p.args = append(p.args, clickhouse.Named(name, v))
	return "{" + name + ":" + chType + "}"
}

func wildcardToLike(pattern string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return strings.ReplaceAll(r.Replace(pattern), "*", "%")
}

func onlyStars(s string) bool {
	return strings.Trim(s, "*") == "" && s != ""
}

// valueCondition is the condition on series_tag.tag_value for a positive filter, or "" if any value matches.
func valueCondition(f query.TagFilter, p *params) string {
	switch f.Type {
	case "literal_or":
		return "tag_value IN " + p.add(f.Values(), "Array(String)")
	case "wildcard":
		if onlyStars(f.Filter) {
			return ""
		}
		return "tag_value LIKE " + p.add(wildcardToLike(f.Filter), "String")
	case "regexp":
		return "match(tag_value, " + p.add(f.Filter, "String") + ")"
	}
	return "" // not_literal_or: only the key has to exist here; values are excluded later
}

// resolveSQL is step 1 of a sub-query: the series matching the metric and tag filters.
func resolveSQL(db, metric string, filters []query.TagFilter, explicit bool, limit int) (string, []any) {
	p := &params{}
	m := p.add(metric, "String")
	where := []string{"metric = " + m}

	var keys []string
	byKey := map[string][]query.TagFilter{}
	for _, f := range filters {
		if _, ok := byKey[f.Tagk]; !ok {
			keys = append(keys, f.Tagk)
		}
		byKey[f.Tagk] = append(byKey[f.Tagk], f)
	}
	if len(keys) > 0 {
		rowConds := make([]string, 0, len(keys))
		for _, k := range keys {
			conds := []string{"tag_key = " + p.add(k, "String")}
			for _, f := range byKey[k] {
				if c := valueCondition(f, p); c != "" {
					conds = append(conds, c)
				}
			}
			rowConds = append(rowConds, "("+strings.Join(conds, " AND ")+")")
		}
		where = append(where, "series_id IN (SELECT series_id FROM "+db+".series_tag WHERE metric = "+m+
			" AND ("+strings.Join(rowConds, " OR ")+") GROUP BY series_id HAVING uniqExact(tag_key) = "+
			strconv.Itoa(len(keys))+")")
		for _, k := range keys {
			for _, f := range byKey[k] {
				if f.Type == "not_literal_or" {
					where = append(where, "NOT has("+p.add(f.Values(), "Array(String)")+", tags["+p.add(k, "String")+"])")
				}
			}
		}
	}
	if explicit {
		where = append(where, "length(tags) = "+strconv.Itoa(len(keys)))
	}
	sql := "SELECT series_id, any(tags) AS series_tags FROM " + db + ".series WHERE " + strings.Join(where, " AND ") +
		" GROUP BY series_id ORDER BY series_id LIMIT " + strconv.Itoa(limit+1)
	return sql, p.args
}

var sqlAggs = map[string]string{"sum": "sum(ds)", "avg": "avg(ds)", "min": "min(ds)", "max": "max(ds)",
	"count": "toFloat64(count())", "dev": "stddevPop(ds)"}

var dsFuncs = map[string]string{"avg": "avg(v)", "sum": "sum(v)", "min": "min(v)", "max": "max(v)",
	"count": "toFloat64(count())", "first": "argMin(v, ts)", "last": "argMax(v, ts)", "dev": "stddevPop(v)"}

func dsExpr(fn string) string {
	if e, ok := dsFuncs[fn]; ok {
		return e
	}
	return "quantile(" + strconv.FormatFloat(query.Percentile(fn), 'g', -1, 64) + ")(v)"
}

// selTable is the external table that carries the selected series and their groups. It replaces
// bound arrays: a parameter is limited in size, an external table is not.
const selTable = "_sel"

// pointsSQL is step 2: read, dedup, downsample and (when groups is non-nil) aggregate in ClickHouse.
// Rows are (key UInt64, bucket Int64, value Float64): key is the group index or the series id.
func pointsSQL(db, metric string, grouped bool, startMs, endMs int64, ds *query.Downsample, aggregator string,
	dedup bool, limit int) (string, []any) {
	p := &params{}
	m := p.add(metric, "String")
	s, e := p.add(startMs, "Int64"), p.add(endMs, "Int64")
	where := "metric = " + m + " AND series_id IN (SELECT series_id FROM " + selTable + ") " +
		"AND ts >= fromUnixTimestamp64Milli(" + s + ", 'UTC') AND ts <= fromUnixTimestamp64Milli(" + e + ", 'UTC')"
	var src string
	if dedup {
		src = "SELECT series_id, ts, argMax(value, ingested_at) AS v FROM " + db + ".points WHERE " + where +
			" GROUP BY series_id, ts"
	} else {
		src = "SELECT series_id, ts, value AS v FROM " + db + ".points WHERE " + where
	}

	var perSeries string
	if ds == nil {
		perSeries = "SELECT series_id, toUnixTimestamp64Milli(ts) AS bucket, v AS ds FROM (" + src + ")"
	} else {
		var bucket string
		if ds.IntervalS == 0 {
			bucket = "toInt64(" + s + ")"
		} else {
			iv := ds.IntervalS * 1000
			bucket = "intDiv(toUnixTimestamp64Milli(ts), " + p.add(iv, "Int64") + ") * " + strconv.FormatInt(iv, 10)
		}
		perSeries = "SELECT series_id, " + bucket + " AS bucket, " + dsExpr(ds.Func) + " AS ds FROM (" + src +
			") GROUP BY series_id, bucket"
	}

	var inner string
	if grouped {
		inner = "SELECT sel.grp AS g, bucket, " + sqlAggs[aggregator] + " AS val FROM (" + perSeries + ") AS d " +
			"INNER JOIN " + selTable + " AS sel ON sel.series_id = d.series_id " +
			"GROUP BY g, bucket ORDER BY g, bucket LIMIT " + strconv.Itoa(limit+1)
		return "SELECT toUInt64(g), toInt64(bucket), toFloat64(val) FROM (" + inner + ")", p.args
	}
	inner = "SELECT series_id, bucket, ds FROM (" + perSeries + ") ORDER BY series_id, bucket LIMIT " + strconv.Itoa(limit+1)
	return "SELECT toUInt64(series_id), toInt64(bucket), toFloat64(ds) FROM (" + inner + ")", p.args
}
