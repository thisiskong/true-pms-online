// Package api serves the HTTP endpoints: POST /api/ingest, POST and GET /api/query, GET /api/health,
// GET /api/suggest and GET /api/stats. Request and response shapes, status codes and error texts are
// kept stable for clients (pollers, the backend's /tsdb proxy, the frontend); DESIGN.md documents them.
package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"true-pms-online/service/tsdb/internal/config"
	"true-pms-online/service/tsdb/internal/ingest"
	"true-pms-online/service/tsdb/internal/jsonw"
	"true-pms-online/service/tsdb/internal/query"
	"true-pms-online/service/tsdb/internal/store"
)

const (
	statsTTL         = 30 * time.Second
	openTSDBStatsTTL = 300 * time.Second
	maxQueryBody     = 16 << 20
)

type Server struct {
	S      *config.Settings
	CH     *store.ClickHouse // nil with TSDB_BACKEND=opentsdb
	OTSDB  *store.OpenTSDB   // nil with TSDB_BACKEND=clickhouse
	Cache  *ingest.SeriesCache
	Log    *slog.Logger
	ingest chan struct{}

	statsMu   sync.Mutex
	statsAt   time.Time
	statsBody []byte
}

func New(s *config.Settings, ch *store.ClickHouse, ot *store.OpenTSDB, log *slog.Logger) *Server {
	return &Server{S: s, CH: ch, OTSDB: ot, Cache: ingest.NewSeriesCache(s.SeriesCache), Log: log,
		ingest: make(chan struct{}, s.IngestConcurrency)}
}

func (srv *Server) backendName() string {
	if srv.OTSDB != nil {
		return srv.OTSDB.Name()
	}
	return srv.CH.Name()
}

// ---- responses ------------------------------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	body := jsonw.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writeError(w http.ResponseWriter, status int, message string, extra ...jsonw.KV) {
	e := jsonw.Obj{{K: "code", V: status}, {K: "message", V: message}}
	writeJSON(w, status, jsonw.Obj{{K: "error", V: append(e, extra...)}})
}

func detail(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, jsonw.Obj{{K: "detail", V: msg}})
}

// ---- routing --------------------------------------------------------------------------------

func (srv *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	type route struct {
		method string
		h      func(http.ResponseWriter, *http.Request)
		open   bool // no API key needed
	}
	var routes []route
	switch r.URL.Path {
	case "/api/ingest":
		routes = []route{{"POST", srv.handleIngest, false}}
	case "/api/query":
		routes = []route{{"POST", srv.handleQueryPost, false}, {"GET", srv.handleQueryGet, false}}
	case "/api/health":
		routes = []route{{"GET", srv.handleHealth, true}}
	case "/api/suggest":
		routes = []route{{"GET", srv.handleSuggest, false}}
	case "/api/stats":
		routes = []route{{"GET", srv.handleStats, false}}
	default:
		detail(w, http.StatusNotFound, "Not Found")
		return
	}
	for _, rt := range routes {
		if r.Method == rt.method || (r.Method == http.MethodHead && rt.method == "GET") {
			if !rt.open && !srv.authorized(r) {
				detail(w, http.StatusUnauthorized, "missing or invalid X-API-Key")
				return
			}
			rt.h(w, r)
			return
		}
	}
	detail(w, http.StatusMethodNotAllowed, "Method Not Allowed")
}

func (srv *Server) authorized(r *http.Request) bool {
	if srv.S.APIKey == "" {
		return true
	}
	return subtle.ConstantTimeCompare([]byte(r.Header.Get("X-API-Key")), []byte(srv.S.APIKey)) == 1
}

// ---- ingest ---------------------------------------------------------------------------------

func (srv *Server) handleIngest(w http.ResponseWriter, r *http.Request) {
	s := srv.S
	if srv.OTSDB != nil {
		writeError(w, 501, "ingest is not available: this service reads from OpenTSDB (TSDB_BACKEND=opentsdb); "+
			"write to OpenTSDB directly")
		return
	}
	if r.ContentLength > s.MaxBody {
		writeError(w, 413, "body larger than "+strconv.FormatInt(s.MaxBody, 10)+" bytes")
		return
	}
	details := true
	if v := r.URL.Query()["details"]; len(v) > 0 {
		b, ok := query.LaxBool(v[len(v)-1])
		if !ok {
			detail(w, 422, "details: Input should be a valid boolean, unable to interpret input")
			return
		}
		details = b
	}

	var body io.Reader = r.Body
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		mr, err := r.MultipartReader()
		if err != nil {
			writeError(w, 400, "multipart upload needs a 'file' field")
			return
		}
		var file io.Reader
		for {
			part, err := mr.NextPart()
			if err != nil {
				break
			}
			if part.FormName() == "file" && part.FileName() != "" {
				file = part
				break
			}
		}
		if file == nil {
			writeError(w, 400, "multipart upload needs a 'file' field")
			return
		}
		body = file
	}

	select { // bounded concurrent ingests: each holds up to two batches in memory
	case srv.ingest <- struct{}{}:
		defer func() { <-srv.ingest }()
	case <-r.Context().Done():
		return
	}

	res := &ingest.Result{}
	err := ingest.Run(r.Context(), body, srv.CH, s, srv.Cache, res)
	var berr *ingest.BodyError
	switch {
	case err == nil:
	case errors.Is(err, ingest.ErrBodyTooLarge):
		writeError(w, 413, "body larger than "+strconv.FormatInt(s.MaxBody, 10)+" bytes uncompressed; "+
			strconv.FormatInt(res.Success, 10)+" points before the limit were stored",
			jsonw.KV{K: "success", V: res.Success})
		return
	case errors.As(err, &berr):
		writeError(w, 400, berr.Error(), jsonw.KV{K: "success", V: res.Success}, jsonw.KV{K: "failed", V: res.Failed})
		return
	default: // storage unreachable or insert rejected
		srv.Log.Error("ingest failed", "err", err)
		writeError(w, 503, "storage error: "+jsonw.Truncate(err.Error(), 300),
			jsonw.KV{K: "success", V: res.Success}, jsonw.KV{K: "failed", V: res.Failed})
		return
	}
	out := jsonw.Obj{{K: "success", V: res.Success}, {K: "failed", V: res.Failed}}
	if details {
		errs := make([]jsonw.Obj, len(res.Errors))
		for i, e := range res.Errors {
			errs[i] = jsonw.Obj{{K: "line", V: e.Line}, {K: "error", V: e.Error}, {K: "text", V: e.Text}}
		}
		out = append(out, jsonw.KV{K: "errors", V: errs})
	}
	status := 200
	if res.Failed > 0 {
		status = 400
	}
	writeJSON(w, status, out)
}

// ---- query ----------------------------------------------------------------------------------

func (srv *Server) limits() query.Limits {
	return query.Limits{MaxSeries: srv.S.MaxSeriesPerQuery, MaxPoints: srv.S.MaxPoints, Concurrency: srv.S.QueryConcurrency}
}

func (srv *Server) run(w http.ResponseWriter, r *http.Request, req *query.QueryIn) {
	var out []jsonw.Obj
	var err error
	if srv.OTSDB != nil {
		out, err = srv.OTSDB.Query(r.Context(), req)
	} else {
		out, err = query.Run(r.Context(), srv.CH, srv.limits(), req)
	}
	var qe *query.Error
	var ue *store.UpstreamError
	switch {
	case err == nil:
		writeJSON(w, 200, out)
	case errors.As(err, &qe):
		writeError(w, 400, qe.Msg)
	case errors.As(err, &ue):
		writeError(w, 502, ue.Msg)
	case r.Context().Err() != nil: // client went away
	default:
		srv.Log.Error("query failed", "err", err)
		writeError(w, 500, "storage error: "+jsonw.Truncate(err.Error(), 300))
	}
}

func (srv *Server) handleQueryPost(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxQueryBody+1))
	if err != nil {
		return
	}
	if len(body) > maxQueryBody {
		writeError(w, 413, "query body larger than "+strconv.Itoa(maxQueryBody)+" bytes")
		return
	}
	req, err := query.DecodeQuery(body)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	srv.run(w, r, req)
}

func last(v []string) string { return v[len(v)-1] }

func flag(qp map[string][]string, k string) bool {
	v, ok := qp[k]
	if !ok {
		return false
	}
	switch strings.ToLower(last(v)) {
	case "", "1", "true", "yes":
		return true
	}
	return false
}

// handleQueryGet: OpenTSDB URL form ?start=1d-ago&end=now&m=avg:1h-max-nan:explicit_tags:in_bw{ip=...,intf=2}
func (srv *Server) handleQueryGet(w http.ResponseWriter, r *http.Request) {
	qp := r.URL.Query()
	ms := qp["m"]
	if len(ms) == 0 {
		writeError(w, 400, "missing m= parameter")
		return
	}
	if _, ok := qp["start"]; !ok {
		writeError(w, 400, "missing start= parameter")
		return
	}
	req := &query.QueryIn{Start: query.TimeVal{Set: true, IsStr: true, Str: last(qp["start"])}, Dedup: true}
	if v, ok := qp["end"]; ok {
		req.End = query.TimeVal{Set: true, IsStr: true, Str: last(v)}
	}
	for _, m := range ms {
		q, err := query.ParseM(m)
		if err != nil {
			writeError(w, 400, err.Error())
			return
		}
		req.Queries = append(req.Queries, q)
	}
	req.MsResolution, req.Arrays, req.ShowQuery = flag(qp, "ms"), flag(qp, "arrays"), flag(qp, "show_query")
	if v, ok := qp["dedup"]; ok {
		switch strings.ToLower(last(v)) {
		case "0", "false", "no":
			req.Dedup = false
		}
	}
	srv.run(w, r, req)
}

// ---- health ---------------------------------------------------------------------------------

func (srv *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var ok bool
	var extra jsonw.Obj
	if srv.OTSDB != nil {
		extra, ok = srv.OTSDB.HealthExtra(ctx)
	} else {
		ok = srv.CH.Ping(ctx) == nil
	}
	status := "ok"
	code := 200
	if !ok {
		status, code = "degraded", 503
	}
	name := srv.backendName()
	// `<backend>: ok` (e.g. "clickhouse": true) is kept for clients written before `storage` existed.
	out := jsonw.Obj{{K: "status", V: status}, {K: "backend", V: name}, {K: "storage", V: ok}, {K: name, V: ok}}
	writeJSON(w, code, append(out, extra...))
}

// ---- suggest and stats ----------------------------------------------------------------------

func (srv *Server) handleSuggest(w http.ResponseWriter, r *http.Request) {
	qp := r.URL.Query()
	tv, ok := qp["type"]
	if !ok {
		detail(w, 422, "type: Field required")
		return
	}
	typ := last(tv)
	maxN := 25
	if v, ok := qp["max"]; ok {
		n, err := strconv.Atoi(strings.TrimSpace(last(v)))
		if err != nil || n < 1 || n > 1000 {
			detail(w, 422, "max: must be an integer from 1 to 1000")
			return
		}
		maxN = n
	}
	if typ != "metrics" && typ != "tagk" && typ != "tagv" {
		writeError(w, 400, "type must be metrics, tagk or tagv")
		return
	}
	get := func(k string) string {
		if v, ok := qp[k]; ok {
			return last(v)
		}
		return ""
	}
	var out []string
	var err error
	if srv.OTSDB != nil {
		out, err = srv.OTSDB.Suggest(r.Context(), typ, get("q"), maxN, get("metric"), get("tagk"))
	} else {
		out, err = srv.CH.Suggest(r.Context(), typ, get("q"), maxN, get("metric"), get("tagk"))
	}
	var ue *store.UpstreamError
	switch {
	case err == nil:
		writeJSON(w, 200, out)
	case errors.As(err, &ue):
		writeError(w, 502, ue.Msg)
	default:
		srv.Log.Error("suggest failed", "err", err)
		writeError(w, 500, "storage error: "+jsonw.Truncate(err.Error(), 300))
	}
}

// handleStats: storage overview plus per-metric series counts and recent activity, cached 30 s
// (5 min for OpenTSDB, whose metric list rarely changes and costs several upstream calls).
func (srv *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	srv.statsMu.Lock()
	if srv.statsBody != nil && time.Now().Before(srv.statsAt) {
		body := srv.statsBody
		srv.statsMu.Unlock()
		writeRaw(w, body)
		return
	}
	srv.statsMu.Unlock()

	var out jsonw.Obj
	ttl := statsTTL
	if srv.OTSDB != nil {
		var err error
		if out, err = srv.OTSDB.Stats(r.Context()); err != nil {
			var ue *store.UpstreamError
			if errors.As(err, &ue) {
				writeError(w, 502, ue.Msg)
			} else {
				writeError(w, 500, err.Error())
			}
			return
		}
		ttl = openTSDBStatsTTL
	} else {
		st, err := srv.CH.Stats(r.Context())
		if err != nil {
			srv.Log.Error("stats failed", "err", err)
			writeError(w, 500, "storage error: "+jsonw.Truncate(err.Error(), 300))
			return
		}
		out = statsBody(srv.S.Database(), st)
	}
	body := jsonw.Marshal(out)
	srv.statsMu.Lock()
	srv.statsBody, srv.statsAt = body, time.Now().Add(ttl)
	srv.statsMu.Unlock()
	writeRaw(w, body)
}

func writeRaw(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(200)
	_, _ = w.Write(body)
}

func orNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func statsBody(db string, st *store.Stats) jsonw.Obj {
	metrics := make([]jsonw.Obj, len(st.Metrics))
	var series uint64
	var lastIngest *int64
	for i, m := range st.Metrics {
		series += m.Series
		if m.LastIngest != nil && *m.LastIngest != 0 && (lastIngest == nil || *m.LastIngest > *lastIngest) {
			lastIngest = m.LastIngest
		}
		metrics[i] = jsonw.Obj{{K: "metric", V: m.Metric}, {K: "series", V: m.Series}, {K: "tag_keys", V: m.TagKeys},
			{K: "rows_24h", V: m.Rows24h}, {K: "last_ts", V: m.LastTs}, {K: "last_ingest", V: m.LastIngest}}
	}
	return jsonw.Obj{
		{K: "backend", V: "clickhouse"}, {K: "database", V: db},
		{K: "rows", V: st.Rows}, {K: "disk_bytes", V: st.DiskBytes}, {K: "uncompressed_bytes", V: st.UncompressedBytes},
		{K: "parts", V: st.Parts}, {K: "days", V: st.Days}, {K: "first_day", V: orNil(st.FirstDay)},
		{K: "last_day", V: orNil(st.LastDay)}, {K: "series", V: series}, {K: "last_ingest", V: lastIngest},
		{K: "metrics", V: metrics},
	}
}
