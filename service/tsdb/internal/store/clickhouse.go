// Package store holds the storage backends: ClickHouse over the native protocol, and a read-only
// pass-through to an existing OpenTSDB.
package store

import (
	"context"
	"crypto/tls"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/ext"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"golang.org/x/sync/errgroup"

	"true-pms-online/service/tsdb/internal/config"
	"true-pms-online/service/tsdb/internal/ingest"
	"true-pms-online/service/tsdb/internal/query"
	sqlfiles "true-pms-online/service/tsdb/sql"
)

// ClickHouse: ReplacingMergeTree tables, dedup at query time (see DESIGN.md).
type ClickHouse struct {
	conn driver.Conn
	db   string
}

// OpenClickHouse connects with database db ("default" for migrations, before tsdb exists).
func OpenClickHouse(s *config.Settings, db string) (*ClickHouse, error) {
	opts := &clickhouse.Options{
		Addr:             []string{s.CHAddr},
		Auth:             clickhouse.Auth{Database: db, Username: s.CHUser, Password: s.CHPassword},
		Settings:         clickhouse.Settings{"max_execution_time": s.QueryTimeoutS},
		DialTimeout:      5 * time.Second,
		MaxOpenConns:     s.CHMaxConns,
		MaxIdleConns:     s.CHMaxConns,
		ConnMaxLifetime:  time.Hour,
		ConnOpenStrategy: clickhouse.ConnOpenInOrder,
	}
	switch s.CHCompression {
	case "lz4", "":
		opts.Compression = &clickhouse.Compression{Method: clickhouse.CompressionLZ4}
	case "zstd":
		opts.Compression = &clickhouse.Compression{Method: clickhouse.CompressionZSTD}
	}
	if s.CHSecure {
		opts.TLS = &tls.Config{}
	}
	conn, err := clickhouse.Open(opts)
	if err != nil {
		return nil, err
	}
	return &ClickHouse{conn: conn, db: s.CHDatabase}, nil
}

func (c *ClickHouse) Name() string { return "clickhouse" }

func (c *ClickHouse) Close() error { return c.conn.Close() }

func (c *ClickHouse) Ping(ctx context.Context) error { return c.conn.Ping(ctx) }

// Exec runs one statement (migrations, tests, benchmarks).
func (c *ClickHouse) Exec(ctx context.Context, sql string) error { return c.conn.Exec(ctx, sql) }

// ---- migrate --------------------------------------------------------------------------------

var tsdbPrefixRE = regexp.MustCompile(`\btsdb\.`)
var createDBRE = regexp.MustCompile(`(DATABASE IF NOT EXISTS) tsdb\b`)

// Statements splits a migration file: one statement per ";" (the files hold no ";" inside a
// statement), comment lines dropped, database `tsdb` renamed to database.
func Statements(text, database string) []string {
	var keep []string
	for _, l := range strings.Split(text, "\n") {
		if !strings.HasPrefix(strings.TrimLeft(l, " \t\r"), "--") {
			keep = append(keep, l)
		}
	}
	body := tsdbPrefixRE.ReplaceAllLiteralString(strings.Join(keep, "\n"), database+".")
	body = createDBRE.ReplaceAllString(body, "${1} "+database)
	var out []string
	for _, st := range strings.Split(body, ";") {
		if st = strings.TrimSpace(st); st != "" {
			out = append(out, st)
		}
	}
	return out
}

// Migrate creates or upgrades the schema in database (applies sql/*.sql in name order).
func (c *ClickHouse) Migrate(ctx context.Context, database string, log func(string)) error {
	names, err := fs.Glob(sqlfiles.FS, "*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, name := range names {
		text, err := fs.ReadFile(sqlfiles.FS, name)
		if err != nil {
			return err
		}
		sts := Statements(string(text), database)
		for _, st := range sts {
			if err := c.conn.Exec(ctx, st); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		log(fmt.Sprintf("%s: %d statement(s)", name, len(sts)))
	}
	return nil
}

// ---- ingest ---------------------------------------------------------------------------------

// Write stores new series first, so a point is never queryable without its series, then the points
// as columnar native inserts, split so one insert never touches more than 50 daily partitions.
func (c *ClickHouse) Write(ctx context.Context, series map[uint64]ingest.NewSeries, cols *ingest.Columns) error {
	if len(series) > 0 {
		metrics := make([]string, 0, len(series))
		ids := make([]uint64, 0, len(series))
		tags := make([]map[string]string, 0, len(series))
		for sid, ns := range series {
			metrics = append(metrics, ns.Metric)
			ids = append(ids, sid)
			tags = append(tags, ns.Tags.Map())
		}
		if err := c.insert(ctx, "INSERT INTO "+c.db+".series (metric, series_id, tags)", metrics, ids, tags); err != nil {
			return fmt.Errorf("insert series: %w", err)
		}
	}
	for _, chunk := range ingest.ChunksByDay(cols) {
		if err := c.insert(ctx, "INSERT INTO "+c.db+".points (metric, series_id, ts, value)",
			chunk.Metric, chunk.SeriesID, chunk.Ts, chunk.Value); err != nil {
			return fmt.Errorf("insert points: %w", err)
		}
	}
	return nil
}

func (c *ClickHouse) insert(ctx context.Context, sql string, columns ...any) error {
	b, err := c.conn.PrepareBatch(ctx, sql)
	if err != nil {
		return err
	}
	for i, col := range columns {
		if err := b.Column(i).Append(col); err != nil {
			_ = b.Abort()
			return err
		}
	}
	return b.Send()
}

// ---- query ----------------------------------------------------------------------------------

func (c *ClickHouse) Resolve(ctx context.Context, metric string, filters []query.TagFilter, explicit bool,
	limit int) ([]query.Series, error) {
	sql, args := resolveSQL(c.db, metric, filters, explicit, limit)
	rows, err := c.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []query.Series
	for rows.Next() {
		var s query.Series
		if err := rows.Scan(&s.ID, &s.Tags); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (c *ClickHouse) Points(ctx context.Context, metric string, ids []uint64, groups []uint32, startMs, endMs int64,
	ds *query.Downsample, aggregator string, dedup bool, limit int) ([]query.Row, error) {
	sel, err := ext.NewTable(selTable, ext.Column("series_id", "UInt64"), ext.Column("grp", "UInt32"))
	if err != nil {
		return nil, err
	}
	for i, id := range ids {
		g := uint32(0)
		if groups != nil {
			g = groups[i]
		}
		if err := sel.Append(id, g); err != nil {
			return nil, err
		}
	}
	sql, args := pointsSQL(c.db, metric, groups != nil, startMs, endMs, ds, aggregator, dedup, limit)
	rows, err := c.conn.Query(clickhouse.Context(ctx, clickhouse.WithExternalTable(sel)), sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []query.Row
	for rows.Next() {
		var r query.Row
		if err := rows.Scan(&r.Key, &r.Bucket, &r.Value); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (c *ClickHouse) Suggest(ctx context.Context, typ, q string, max int, metric, tagk string) ([]string, error) {
	args := []any{clickhouse.Named("q", q), clickhouse.Named("max", uint32(max))}
	var sql string
	if typ == "metrics" {
		sql = "SELECT DISTINCT metric AS v FROM " + c.db + ".series WHERE startsWith(metric, {q:String}) " +
			"ORDER BY v LIMIT {max:UInt32}"
	} else {
		col := "tag_value"
		if typ == "tagk" {
			col = "tag_key"
		}
		where := []string{"startsWith(" + col + ", {q:String})"}
		if metric != "" {
			where = append(where, "metric = {metric:String}")
			args = append(args, clickhouse.Named("metric", metric))
		}
		if typ == "tagv" && tagk != "" {
			where = append(where, "tag_key = {tagk:String}")
			args = append(args, clickhouse.Named("tagk", tagk))
		}
		sql = "SELECT DISTINCT toString(" + col + ") AS v FROM " + c.db + ".series_tag WHERE " +
			strings.Join(where, " AND ") + " ORDER BY v LIMIT {max:UInt32}"
	}
	rows, err := c.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ---- stats ----------------------------------------------------------------------------------

type MetricStats struct {
	Metric     string
	Series     uint64
	TagKeys    []string
	Rows24h    uint64
	LastTs     *int64
	LastIngest *int64
}

type Stats struct {
	Rows, DiskBytes, UncompressedBytes, Parts, Days uint64
	FirstDay, LastDay                               string
	Metrics                                         []*MetricStats // sorted by metric
}

func (c *ClickHouse) Stats(ctx context.Context) (*Stats, error) {
	st := &Stats{}
	per := map[string]*MetricStats{}
	var keys map[string][]string
	type recent struct {
		n                uint64
		lastTs, lastIngs int64
	}
	recents := map[string]recent{}

	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		row := c.conn.QueryRow(gctx, "SELECT sum(rows), sum(bytes_on_disk), sum(data_uncompressed_bytes), count(), "+
			"uniqExact(partition), min(partition), max(partition) FROM system.parts "+
			"WHERE database = {db:String} AND table = 'points' AND active", clickhouse.Named("db", c.db))
		return row.Scan(&st.Rows, &st.DiskBytes, &st.UncompressedBytes, &st.Parts, &st.Days, &st.FirstDay, &st.LastDay)
	})
	var series []*MetricStats
	g.Go(func() error {
		rows, err := c.conn.Query(gctx, "SELECT toString(metric), uniqExact(series_id) AS n FROM "+c.db+".series GROUP BY metric")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			m := &MetricStats{TagKeys: []string{}}
			if err := rows.Scan(&m.Metric, &m.Series); err != nil {
				return err
			}
			series = append(series, m)
		}
		return rows.Err()
	})
	g.Go(func() error {
		rows, err := c.conn.Query(gctx, "SELECT toString(metric), arrayMap(k -> toString(k), groupUniqArray(tag_key)) FROM "+
			c.db+".series_tag GROUP BY metric")
		if err != nil {
			return err
		}
		defer rows.Close()
		keys = map[string][]string{}
		for rows.Next() {
			var m string
			var ks []string
			if err := rows.Scan(&m, &ks); err != nil {
				return err
			}
			keys[m] = ks
		}
		return rows.Err()
	})
	g.Go(func() error {
		// Last 24 h only, so partition pruning keeps this cheap at any table size. Row counts include
		// duplicates that background merges have not collapsed yet.
		rows, err := c.conn.Query(gctx, "SELECT toString(metric), count(), toUnixTimestamp64Milli(max(ts)), "+
			"toUnixTimestamp64Milli(max(ingested_at)) FROM "+c.db+".points WHERE ts >= now64(3) - INTERVAL 1 DAY GROUP BY metric")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m string
			var r recent
			if err := rows.Scan(&m, &r.n, &r.lastTs, &r.lastIngs); err != nil {
				return err
			}
			recents[m] = r
		}
		return rows.Err()
	})
	if err := g.Wait(); err != nil {
		return nil, err
	}
	for _, m := range series {
		per[m.Metric] = m
		if ks, ok := keys[m.Metric]; ok {
			sort.Strings(ks)
			m.TagKeys = ks
		}
		if r, ok := recents[m.Metric]; ok {
			m.Rows24h = r.n
			lt, li := r.lastTs, r.lastIngs
			m.LastTs, m.LastIngest = &lt, &li
		}
	}
	sort.Slice(series, func(i, j int) bool { return series[i].Metric < series[j].Metric })
	st.Metrics = series
	return st, nil
}
