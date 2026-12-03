package query

import (
	"math"
	"slices"
	"sort"
	"strconv"

	"true-pms-online/service/tsdb/internal/jsonw"
)

// Series is one resolved series: id and tags.
type Series struct {
	ID   uint64
	Tags map[string]string
}

// Group is one output element: the series whose group-by tag values are equal.
type Group struct {
	Key    []string
	Series []Series
}

func MakeGroups(series []Series, groupKeys []string, aggregator string) []*Group {
	if aggregator == "none" {
		out := make([]*Group, len(series))
		for i, s := range series {
			out[i] = &Group{Key: []string{strconv.FormatUint(s.ID, 10)}, Series: []Series{s}}
		}
		return out
	}
	byKey := map[string]*Group{}
	var order []*Group
	for _, s := range series {
		key := make([]string, len(groupKeys))
		for i, k := range groupKeys {
			key[i] = s.Tags[k]
		}
		mk := joinKey(key)
		g, ok := byKey[mk]
		if !ok {
			g = &Group{Key: key}
			byKey[mk] = g
			order = append(order, g)
		}
		g.Series = append(g.Series, s)
	}
	sort.Slice(order, func(i, j int) bool { return slices.Compare(order[i].Key, order[j].Key) < 0 })
	return order
}

func joinKey(k []string) string {
	n := 0
	for _, s := range k {
		n += len(s) + 1
	}
	b := make([]byte, 0, n)
	for _, s := range k {
		b = append(b, s...)
		b = append(b, 0)
	}
	return string(b)
}

// GroupTags: OpenTSDB `tags` are keys with one value across the group, `aggregateTags` the rest.
func GroupTags(g *Group) (jsonw.Obj, []string) {
	all := map[string]struct{}{}
	for _, s := range g.Series {
		for k := range s.Tags {
			all[k] = struct{}{}
		}
	}
	keys := make([]string, 0, len(all))
	for k := range all {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	common := jsonw.Obj{}
	agg := []string{}
	for _, k := range keys {
		v0, ok := g.Series[0].Tags[k]
		same := ok
		for _, s := range g.Series[1:] {
			if v, ok := s.Tags[k]; !ok || v != v0 {
				same = false
				break
			}
		}
		if same {
			common = append(common, jsonw.KV{K: k, V: v0})
		} else {
			agg = append(agg, k)
		}
	}
	return common, agg
}

// FillBuckets: every bucket of the range when the fill policy emits empty buckets, else nil.
func FillBuckets(ds *Downsample, startMs, endMs int64) []int64 {
	if ds == nil || ds.Fill == "none" {
		return nil
	}
	if ds.IntervalS == 0 {
		return []int64{startMs}
	}
	iv := ds.IntervalS * 1000
	var out []int64
	for b := startMs - startMs%iv; b <= endMs; b += iv {
		out = append(out, b)
	}
	return out
}

func BucketCount(ds *Downsample, startMs, endMs int64) int64 {
	if ds == nil {
		return 0
	}
	if ds.IntervalS == 0 {
		return 1
	}
	iv := ds.IntervalS * 1000
	return (endMs-(startMs-startMs%iv))/iv + 1
}

// value is a data point value; null for empty buckets with fill nan/null.
type value struct {
	v    float64
	null bool
}

func agg(aggregator string, vals []float64) value {
	if len(vals) == 0 {
		if aggregator == "zimsum" {
			return value{v: 0}
		}
		return value{null: true}
	}
	switch aggregator {
	case "sum", "zimsum":
		s := 0.0
		for _, v := range vals {
			s += v
		}
		return value{v: s}
	case "avg":
		s := 0.0
		for _, v := range vals {
			s += v
		}
		return value{v: s / float64(len(vals))}
	case "min", "mimmin":
		return value{v: slices.Min(vals)}
	case "max", "mimmax":
		return value{v: slices.Max(vals)}
	case "count":
		return value{v: float64(len(vals))}
	case "dev": // population standard deviation (statistics.pstdev)
		s := 0.0
		for _, v := range vals {
			s += v
		}
		mean := s / float64(len(vals))
		ss := 0.0
		for _, v := range vals {
			ss += (v - mean) * (v - mean)
		}
		return value{v: math.Sqrt(ss / float64(len(vals)))}
	case "none":
		return value{v: vals[0]}
	}
	panic("unknown aggregator " + aggregator)
}

// AggregateInService is the cross-series step done in the service (fill zero, zimsum/mimmin/mimmax,
// aggregator none): per-series buckets in, one value per bucket out.
func AggregateInService(g *Group, perSeries map[uint64]map[int64]float64, aggregator string, ds *Downsample,
	buckets []int64) map[int64]value {
	zero := ds != nil && ds.Fill == "zero"
	keys := buckets
	if keys == nil {
		set := map[int64]struct{}{}
		for _, s := range g.Series {
			for b := range perSeries[s.ID] {
				set[b] = struct{}{}
			}
		}
		keys = make([]int64, 0, len(set))
		for b := range set {
			keys = append(keys, b)
		}
		slices.Sort(keys)
	}
	out := make(map[int64]value, len(keys))
	vals := make([]float64, 0, len(g.Series))
	for _, b := range keys {
		vals = vals[:0]
		for _, s := range g.Series {
			v, ok := perSeries[s.ID][b]
			if ok {
				vals = append(vals, v)
			} else if zero {
				vals = append(vals, 0)
			}
		}
		out[b] = agg(aggregator, vals)
	}
	return out
}

// DPS is the `dps` of one result: sorted buckets, written as an object or as [[ts, v], ...].
type DPS struct {
	Buckets []int64
	Vals    []value
	Arrays  bool
}

func (d *DPS) AppendJSON(b []byte) []byte {
	if d.Arrays {
		b = append(b, '[')
		for i, ts := range d.Buckets {
			if i > 0 {
				b = append(b, ',')
			}
			b = append(b, '[')
			b = strconv.AppendInt(b, ts, 10)
			b = append(b, ',')
			b = appendValue(b, d.Vals[i])
			b = append(b, ']')
		}
		return append(b, ']')
	}
	b = append(b, '{')
	for i, ts := range d.Buckets {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, '"')
		b = strconv.AppendInt(b, ts, 10)
		b = append(b, '"', ':')
		b = appendValue(b, d.Vals[i])
	}
	return append(b, '}')
}

func (d *DPS) Len() int { return len(d.Buckets) }

func appendValue(b []byte, v value) []byte {
	if v.null {
		return append(b, "null"...)
	}
	return jsonw.AppendFloat(b, v.v)
}

// FormatDPS applies the fill policy and the output options. With buckets (fill nan/null/zero), the
// output has exactly those buckets; without, the buckets that have data. Without msResolution,
// buckets are in seconds; buckets falling in the same second keep the last value.
func FormatDPS(dps map[int64]value, buckets []int64, ds *Downsample, msResolution, arrays bool) *DPS {
	var keys []int64
	var vals []value
	if buckets != nil {
		empty := value{null: true}
		if ds.Fill == "zero" {
			empty = value{v: 0}
		}
		keys = buckets
		vals = make([]value, len(buckets))
		for i, b := range buckets {
			if v, ok := dps[b]; ok {
				vals[i] = v
			} else {
				vals[i] = empty
			}
		}
	} else {
		keys = make([]int64, 0, len(dps))
		for b := range dps {
			keys = append(keys, b)
		}
		slices.Sort(keys)
		vals = make([]value, len(keys))
		for i, b := range keys {
			vals[i] = dps[b]
		}
	}
	if !msResolution {
		outK := make([]int64, 0, len(keys))
		outV := make([]value, 0, len(keys))
		for i, b := range keys {
			s := floorDiv(b, 1000)
			if n := len(outK); n > 0 && outK[n-1] == s {
				outV[n-1] = vals[i]
				continue
			}
			outK = append(outK, s)
			outV = append(outV, vals[i])
		}
		keys, vals = outK, outV
	}
	return &DPS{Buckets: keys, Vals: vals, Arrays: arrays}
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}
