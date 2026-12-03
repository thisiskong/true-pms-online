package ingest

import (
	"context"
	"errors"
	"sort"
)

const (
	DayMs            = 86_400_000
	MaxDaysPerInsert = 50 // ClickHouse rejects inserts touching > 100 partitions by default
)

// ErrCollision: two different series hash to the same id in this process; the point is rejected.
var ErrCollision = errors.New("series id collision with another series; point rejected")

// NewSeries is a series row to write before its points.
type NewSeries struct {
	Metric    string
	Tags      *TagSet
	Canonical string
}

// Columns is a columnar batch of points.
type Columns struct {
	Metric   []string
	SeriesID []uint64
	Ts       []int64 // ms
	Value    []float64
}

func (c *Columns) Len() int { return len(c.Ts) }

func (c *Columns) reset() {
	c.Metric, c.SeriesID, c.Ts, c.Value = c.Metric[:0], c.SeriesID[:0], c.Ts[:0], c.Value[:0]
}

// Writer stores new series, then points. Writing a known series or an existing (series, ts) again
// must be harmless: last write wins.
type Writer interface {
	Write(ctx context.Context, series map[uint64]NewSeries, cols *Columns) error
}

// Batch collects the points of one request between flushes.
type Batch struct {
	cache     *SeriesCache
	gen       uint64
	cols      *Columns
	newSeries map[uint64]NewSeries
	buf       []byte
}

func NewBatch(cache *SeriesCache, capacity int) *Batch {
	return &Batch{cache: cache, gen: 1, cols: newColumns(capacity), newSeries: map[uint64]NewSeries{}}
}

func newColumns(capacity int) *Columns {
	return &Columns{Metric: make([]string, 0, capacity), SeriesID: make([]uint64, 0, capacity),
		Ts: make([]int64, 0, capacity), Value: make([]float64, 0, capacity)}
}

func (b *Batch) Len() int { return b.cols.Len() }

// Add appends one parsed point. A series is checked against the cache once per batch: through the
// tag set's memo, later lines of the same series cost no hashing and no locking.
func (b *Batch) Add(metric string, tags *TagSet, ts int64, v float64) error {
	idx := -1
	for i := range tags.memo {
		if tags.memo[i].metric == metric {
			idx = i
			break
		}
	}
	if idx < 0 {
		b.buf = appendCanonical(b.buf[:0], metric, tags)
		tags.memo = append(tags.memo, memo{metric: metric, sid: SeriesID(b.buf)})
		idx = len(tags.memo) - 1
	}
	m := &tags.memo[idx]
	if m.gen != b.gen {
		b.buf = appendCanonical(b.buf[:0], metric, tags)
		if known, ok := b.cache.Lookup(m.sid); ok {
			if known != string(b.buf) {
				return ErrCollision
			}
		} else if ns, ok := b.newSeries[m.sid]; ok {
			if ns.Canonical != string(b.buf) {
				return ErrCollision
			}
		} else {
			b.newSeries[m.sid] = NewSeries{Metric: metric, Tags: tags, Canonical: string(b.buf)}
		}
		m.gen = b.gen
	}
	c := b.cols
	c.Metric = append(c.Metric, metric)
	c.SeriesID = append(c.SeriesID, m.sid)
	c.Ts = append(c.Ts, ts)
	c.Value = append(c.Value, v)
	return nil
}

// take hands out the current points and series and starts a new batch generation in `next`.
func (b *Batch) take(next *Columns) (*Columns, map[uint64]NewSeries) {
	cols, series := b.cols, b.newSeries
	next.reset()
	b.cols, b.newSeries = next, map[uint64]NewSeries{}
	b.gen++
	return cols, series
}

func appendCanonical(buf []byte, metric string, tags *TagSet) []byte {
	buf = append(buf, metric...)
	if tags.Tail != "" {
		buf = append(buf, 0)
		buf = append(buf, tags.Tail...)
	}
	return buf
}

// ChunksByDay splits columns so no chunk spans MaxDaysPerInsert days (one insert may touch at most
// max_partitions_per_insert_block daily partitions). Usually returns the columns unchanged.
func ChunksByDay(c *Columns) []*Columns {
	if c.Len() == 0 {
		return []*Columns{c}
	}
	first, last := c.Ts[0]/DayMs, c.Ts[0]/DayMs
	for _, t := range c.Ts {
		first, last = min(first, t/DayMs), max(last, t/DayMs)
	}
	if last-first < MaxDaysPerInsert { // span fits, so the number of distinct days does too
		return []*Columns{c}
	}
	days := map[int64]struct{}{}
	for _, t := range c.Ts {
		days[t/DayMs] = struct{}{}
	}
	if len(days) <= MaxDaysPerInsert {
		return []*Columns{c}
	}
	order := make([]int, c.Len())
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool { return c.Ts[order[i]] < c.Ts[order[j]] })
	var out []*Columns
	for start := 0; start < len(order); {
		firstDay := c.Ts[order[start]] / DayMs
		end := start
		for end < len(order) && c.Ts[order[end]]/DayMs < firstDay+MaxDaysPerInsert {
			end++
		}
		chunk := newColumns(end - start)
		for _, i := range order[start:end] {
			chunk.Metric = append(chunk.Metric, c.Metric[i])
			chunk.SeriesID = append(chunk.SeriesID, c.SeriesID[i])
			chunk.Ts = append(chunk.Ts, c.Ts[i])
			chunk.Value = append(chunk.Value, c.Value[i])
		}
		out = append(out, chunk)
		start = end
	}
	return out
}
