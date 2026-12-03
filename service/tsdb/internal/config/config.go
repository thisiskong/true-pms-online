// Package config reads the service settings from the environment and an optional .env file.
//
// Every setting is listed in DESIGN.md "Configuration (environment)" and .env.example.
package config

import (
	"bufio"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
)

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type Settings struct {
	Backend     string // clickhouse | opentsdb
	OpenTSDBURL string

	// ClickHouse native protocol. CH_NATIVE_URL, e.g. clickhouse://localhost:19000 or
	// clickhouse://ch:9440?secure=true.
	CHAddr        string
	CHSecure      bool
	CHUser        string
	CHPassword    string
	CHDatabase    string
	CHMaxConns    int
	CHCompression string // lz4 | zstd | none

	Listen            string
	APIKey            string
	MaxRetentionDays  int
	FutureToleranceS  int
	MaxTags           int
	MaxBody           int64
	BatchRows         int
	SeriesCache       int
	MaxErrors         int
	MaxSeriesPerQuery int
	MaxPoints         int
	QueryConcurrency  int
	QueryTimeoutS     int
	IngestConcurrency int
}

// Database is the namespace shown in /api/health and /api/stats: the ClickHouse database, or the
// OpenTSDB URL in pass-through mode.
func (s *Settings) Database() string {
	if s.Backend == "opentsdb" {
		return s.OpenTSDBURL
	}
	return s.CHDatabase
}

// Load reads the environment, falling back to ./.env for names the environment does not set
// (real environment variables win).
func Load() (*Settings, error) {
	return load(os.LookupEnv, ".env")
}

// LoadFrom is Load with another .env file (tests run in their package directory).
func LoadFrom(dotenv string) (*Settings, error) {
	return load(os.LookupEnv, dotenv)
}

func load(lookup func(string) (string, bool), dotenv string) (*Settings, error) {
	file := readDotenv(dotenv)
	get := func(name, def string) string {
		if v, ok := lookup(name); ok {
			return v
		}
		if v, ok := file[name]; ok {
			return v
		}
		return def
	}
	var errs []string
	geti := func(name string, def int) int {
		v := strings.TrimSpace(get(name, strconv.Itoa(def)))
		n, err := strconv.Atoi(v)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: not an integer: %q", name, v))
			return def
		}
		return n
	}

	s := &Settings{
		Backend:           strings.ToLower(strings.TrimSpace(get("TSDB_BACKEND", "clickhouse"))),
		OpenTSDBURL:       get("OPENTSDB_URL", ""),
		CHUser:            get("CH_USER", "default"),
		CHPassword:        get("CH_PASSWORD", ""),
		CHDatabase:        get("CH_DATABASE", "tsdb"),
		CHMaxConns:        geti("CH_MAX_CONNS", 32),
		CHCompression:     strings.ToLower(get("CH_COMPRESSION", "lz4")),
		Listen:            get("TSDB_LISTEN", ":8080"),
		APIKey:            get("TSDB_API_KEY", ""),
		MaxRetentionDays:  geti("TSDB_MAX_RETENTION_DAYS", 400),
		FutureToleranceS:  geti("TSDB_FUTURE_TOLERANCE_S", 600),
		MaxTags:           geti("TSDB_MAX_TAGS", 8),
		MaxBody:           int64(geti("TSDB_MAX_BODY", 512*1024*1024)),
		BatchRows:         geti("TSDB_BATCH_ROWS", 200_000),
		SeriesCache:       geti("TSDB_SERIES_CACHE", 1_000_000),
		MaxErrors:         geti("TSDB_MAX_ERRORS", 100),
		MaxSeriesPerQuery: geti("TSDB_MAX_SERIES_PER_QUERY", 20_000),
		MaxPoints:         geti("TSDB_MAX_POINTS", 5_000_000),
		QueryConcurrency:  geti("TSDB_QUERY_CONCURRENCY", 8),
		QueryTimeoutS:     geti("TSDB_QUERY_TIMEOUT_S", 30),
		IngestConcurrency: geti("TSDB_INGEST_CONCURRENCY", 16),
	}

	if err := s.setNative(get("CH_NATIVE_URL", "clickhouse://localhost:19000")); err != nil {
		errs = append(errs, err.Error())
	}

	switch s.Backend {
	case "clickhouse", "opentsdb":
	default:
		errs = append(errs, fmt.Sprintf("TSDB_BACKEND: must be clickhouse or opentsdb, got %q", s.Backend))
	}
	if !identRE.MatchString(s.CHDatabase) {
		// Interpolated into SQL as an identifier, so only plain names are allowed.
		errs = append(errs, fmt.Sprintf("CH_DATABASE: must be a plain identifier ([A-Za-z_][A-Za-z0-9_]*), got %q", s.CHDatabase))
	}
	switch s.CHCompression {
	case "lz4", "zstd", "none", "":
	default:
		errs = append(errs, fmt.Sprintf("CH_COMPRESSION: must be lz4, zstd or none, got %q", s.CHCompression))
	}
	for name, v := range map[string]int{"TSDB_MAX_TAGS": s.MaxTags, "TSDB_BATCH_ROWS": s.BatchRows,
		"TSDB_SERIES_CACHE": s.SeriesCache, "TSDB_QUERY_CONCURRENCY": s.QueryConcurrency,
		"TSDB_QUERY_TIMEOUT_S": s.QueryTimeoutS, "CH_MAX_CONNS": s.CHMaxConns, "TSDB_INGEST_CONCURRENCY": s.IngestConcurrency} {
		if v <= 0 {
			errs = append(errs, fmt.Sprintf("%s: must be > 0, got %d", name, v))
		}
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("invalid settings:\n  %s", strings.Join(errs, "\n  "))
	}
	return s, nil
}

func (s *Settings) setNative(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "clickhouse" && u.Scheme != "tcp") {
		return fmt.Errorf("CH_NATIVE_URL: expected clickhouse://host:port, got %q", raw)
	}
	s.CHAddr = u.Host
	if u.Port() == "" {
		if u.Query().Get("secure") == "true" {
			s.CHAddr += ":9440"
		} else {
			s.CHAddr += ":9000"
		}
	}
	s.CHSecure = u.Query().Get("secure") == "true"
	if u.User != nil { // credentials in the URL win over CH_USER / CH_PASSWORD
		s.CHUser = u.User.Username()
		if p, ok := u.User.Password(); ok {
			s.CHPassword = p
		}
	}
	return nil
}

// readDotenv parses KEY=VALUE lines; # comments, blank lines and optional quotes. Missing file: empty.
func readDotenv(path string) map[string]string {
	out := map[string]string{}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.ToUpper(strings.TrimSpace(k)), strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
			v = v[1 : len(v)-1]
		} else if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		out[k] = v
	}
	return out
}
