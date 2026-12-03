package ingest

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/zeebo/xxh3"
)

// SeriesID is xxh3_64 (seed 0) of the canonical series.
func SeriesID(canonical []byte) uint64 { return xxh3.Hash(canonical) }

const cacheShards = 64

// SeriesCache holds the ids already written to the series table, mapped to their canonical form.
//
// One cache serves the whole process. It is only an
// optimization: writing a known series again is harmless (ReplacingMergeTree). Entries are added
// only after the series row was written, so a failed write never hides a series from later
// requests. The canonical form is kept so a hash collision inside this process is detected. A shard
// is cleared when full, and every shard once a day, so series.updated_at is refreshed for live series.
type SeriesCache struct {
	shards   [cacheShards]cacheShard
	perShard int
	day      atomic.Int64
}

type cacheShard struct {
	mu  sync.RWMutex
	ids map[uint64]string
}

func NewSeriesCache(maxSize int) *SeriesCache {
	c := &SeriesCache{perShard: max(1, maxSize/cacheShards)}
	for i := range c.shards {
		c.shards[i].ids = make(map[uint64]string)
	}
	c.day.Store(today())
	return c
}

func today() int64 { return time.Now().Unix() / 86400 }

func (c *SeriesCache) shard(sid uint64) *cacheShard { return &c.shards[sid%cacheShards] }

func (c *SeriesCache) rollDay() {
	d := today()
	if old := c.day.Load(); d != old && c.day.CompareAndSwap(old, d) {
		for i := range c.shards {
			s := &c.shards[i]
			s.mu.Lock()
			clear(s.ids)
			s.mu.Unlock()
		}
	}
}

// Lookup returns the canonical form registered for sid, if any.
func (c *SeriesCache) Lookup(sid uint64) (string, bool) {
	c.rollDay()
	s := c.shard(sid)
	s.mu.RLock()
	v, ok := s.ids[sid]
	s.mu.RUnlock()
	return v, ok
}

// AddAll registers series that were written successfully.
func (c *SeriesCache) AddAll(series map[uint64]NewSeries) {
	for sid, ns := range series {
		s := c.shard(sid)
		s.mu.Lock()
		if len(s.ids) >= c.perShard {
			clear(s.ids)
		}
		s.ids[sid] = ns.Canonical
		s.mu.Unlock()
	}
}

// Len is the number of cached ids.
func (c *SeriesCache) Len() int {
	n := 0
	for i := range c.shards {
		s := &c.shards[i]
		s.mu.RLock()
		n += len(s.ids)
		s.mu.RUnlock()
	}
	return n
}

// Clear empties the cache (tests).
func (c *SeriesCache) Clear() {
	for i := range c.shards {
		s := &c.shards[i]
		s.mu.Lock()
		clear(s.ids)
		s.mu.Unlock()
	}
}
