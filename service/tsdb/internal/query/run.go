package query

import (
	"context"
	"strconv"

	"golang.org/x/sync/errgroup"

	"true-pms-online/service/tsdb/internal/ingest"
	"true-pms-online/service/tsdb/internal/jsonw"
)

// Row is one row of step 2: (group or series id, bucket ms, value).
type Row struct {
	Key    uint64
	Bucket int64
	Value  float64
}

// Backend is the storage side of a query.
type Backend interface {
	// Resolve returns the series of metric matching every filter, at most limit+1.
	Resolve(ctx context.Context, metric string, filters []TagFilter, explicit bool, limit int) ([]Series, error)
	// Points returns (group, bucket, value) rows when groups is non-nil (aggregated in the database),
	// else (series_id, bucket, value). groups[i] is the group of ids[i]. At most limit+1 rows.
	Points(ctx context.Context, metric string, ids []uint64, groups []uint32, startMs, endMs int64,
		ds *Downsample, aggregator string, dedup bool, limit int) ([]Row, error)
}

type Limits struct {
	MaxSeries   int
	MaxPoints   int
	Concurrency int
}

// SubQuery is a validated sub-query.
type SubQuery struct {
	Src        *SubQueryIn
	Metric     string
	Aggregator string
	DS         *Downsample
	Filters    []TagFilter
	Explicit   bool
}

func (sq *SubQuery) GroupKeys() []string {
	var keys []string
	for _, f := range sq.Filters {
		if f.GroupBy && !contains(keys, f.Tagk) {
			keys = append(keys, f.Tagk)
		}
	}
	return keys
}

// SQL cross-series aggregators: their "skip missing" semantics match a plain SQL GROUP BY.
var sqlAggs = map[string]bool{"sum": true, "avg": true, "min": true, "max": true, "count": true, "dev": true}

func AggregateInSQL(aggregator string, ds *Downsample) bool {
	return sqlAggs[aggregator] && (ds == nil || ds.Fill != "zero")
}

func Validate(q *SubQueryIn) (*SubQuery, error) {
	if !ingest.ValidName(q.Metric) {
		return nil, qerr("invalid metric name " + jsonw.Repr(q.Metric))
	}
	if q.Rate {
		return nil, qerr("rate is not supported yet")
	}
	filters := TagsToFilters(q.Tags)
	for _, f := range q.Filters {
		filters = append(filters, TagFilter{Tagk: f.Tagk, Type: f.Type, Filter: f.Filter, GroupBy: f.GroupBy})
	}
	for _, f := range filters {
		if err := CheckFilter(f); err != nil {
			return nil, err
		}
	}
	if err := CheckAggregator(q.Aggregator); err != nil {
		return nil, err
	}
	ds, err := ParseDownsample(q.Downsample)
	if err != nil {
		return nil, err
	}
	if q.ExplicitTags && len(filters) == 0 {
		return nil, qerr("explicitTags requires at least one tag filter (every series has tags)")
	}
	return &SubQuery{Src: q, Metric: q.Metric, Aggregator: q.Aggregator, DS: ds, Filters: filters,
		Explicit: q.ExplicitTags}, nil
}

func runSub(ctx context.Context, b Backend, lim Limits, sq *SubQuery, startMs, endMs int64, req *QueryIn) ([]jsonw.Obj, error) {
	series, err := b.Resolve(ctx, sq.Metric, sq.Filters, sq.Explicit, lim.MaxSeries)
	if err != nil {
		return nil, err
	}
	if len(series) > lim.MaxSeries {
		return nil, qerr("query for " + jsonw.Repr(sq.Metric) + " matches more than " +
			strconv.Itoa(lim.MaxSeries) + " series; narrow the tag filters")
	}
	if len(series) == 0 {
		return nil, nil
	}
	groups := MakeGroups(series, sq.GroupKeys(), sq.Aggregator)

	buckets := FillBuckets(sq.DS, startMs, endMs)
	if n := BucketCount(sq.DS, startMs, endMs); n > 0 && n*int64(len(groups)) > int64(lim.MaxPoints) {
		return nil, qerr("query for " + jsonw.Repr(sq.Metric) + " would return about " +
			strconv.FormatInt(n*int64(len(groups)), 10) + " points (limit " + strconv.Itoa(lim.MaxPoints) +
			"); use a coarser downsample or a shorter range")
	}

	ids := make([]uint64, len(series))
	for i, s := range series {
		ids[i] = s.ID
	}
	inSQL := AggregateInSQL(sq.Aggregator, sq.DS)
	var gidx []uint32
	if inSQL {
		index := make(map[uint64]uint32, len(series))
		for i, g := range groups {
			for _, s := range g.Series {
				index[s.ID] = uint32(i)
			}
		}
		gidx = make([]uint32, len(ids))
		for i, id := range ids {
			gidx[i] = index[id]
		}
	}
	rows, err := b.Points(ctx, sq.Metric, ids, gidx, startMs, endMs, sq.DS, sq.Aggregator, req.Dedup, lim.MaxPoints)
	if err != nil {
		return nil, err
	}
	if len(rows) > lim.MaxPoints {
		return nil, qerr("query for " + jsonw.Repr(sq.Metric) + " returns more than " +
			strconv.Itoa(lim.MaxPoints) + " points; use a downsample or a shorter range")
	}

	type result struct {
		g   *Group
		dps map[int64]value
	}
	var results []result
	if inSQL {
		perGroup := map[uint64]map[int64]value{}
		for _, r := range rows {
			m := perGroup[r.Key]
			if m == nil {
				m = map[int64]value{}
				perGroup[r.Key] = m
			}
			m[r.Bucket] = value{v: r.Value}
		}
		for i, g := range groups {
			if m, ok := perGroup[uint64(i)]; ok {
				results = append(results, result{g, m})
			}
		}
	} else {
		perSeries := map[uint64]map[int64]float64{}
		for _, r := range rows {
			m := perSeries[r.Key]
			if m == nil {
				m = map[int64]float64{}
				perSeries[r.Key] = m
			}
			m[r.Bucket] = r.Value
		}
		for _, g := range groups {
			has := false
			for _, s := range g.Series {
				if _, ok := perSeries[s.ID]; ok {
					has = true
					break
				}
			}
			if has {
				results = append(results, result{g, AggregateInService(g, perSeries, sq.Aggregator, sq.DS, buckets)})
			}
		}
	}

	out := make([]jsonw.Obj, 0, len(results))
	for _, r := range results { // groups without any point in the range are left out, as in OpenTSDB
		tags, aggTags := GroupTags(r.g)
		item := jsonw.Obj{
			{K: "metric", V: sq.Metric},
			{K: "tags", V: tags},
			{K: "aggregateTags", V: aggTags},
			{K: "dps", V: FormatDPS(r.dps, buckets, sq.DS, req.MsResolution, req.Arrays)},
		}
		if req.ShowQuery {
			item = append(item, jsonw.KV{K: "query", V: sq.Src.Dump()})
		}
		out = append(out, item)
	}
	return out, nil
}

// Run validates every sub-query (all 400s before any query runs), then runs them concurrently.
// Results are in request order.
func Run(ctx context.Context, b Backend, lim Limits, req *QueryIn) ([]jsonw.Obj, error) {
	now := NowMs()
	startMs, err := ParseTime(req.Start, now, "start")
	if err != nil {
		return nil, err
	}
	endMs, err := ParseTime(req.End, now, "end")
	if err != nil {
		return nil, err
	}
	if startMs > endMs {
		return nil, qerr("start must not be after end")
	}
	subs := make([]*SubQuery, len(req.Queries))
	for i := range req.Queries {
		if subs[i], err = Validate(&req.Queries[i]); err != nil {
			return nil, err
		}
	}

	parts := make([][]jsonw.Obj, len(subs))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(max(1, lim.Concurrency))
	for i, sq := range subs {
		g.Go(func() error {
			res, err := runSub(gctx, b, lim, sq, startMs, endMs, req)
			parts[i] = res
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	var out []jsonw.Obj
	for i, part := range parts {
		for _, item := range part {
			if req.ShowQuery { // like OpenTSDB: say which sub-query each result came from
				q, _ := item.Get("query")
				item.Set("query", q.(jsonw.Obj).Set("index", i))
			}
			out = append(out, item)
		}
	}
	if out == nil {
		out = []jsonw.Obj{}
	}
	return out, nil
}
