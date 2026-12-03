// Command httpbench benchmarks the tsdb service over HTTP, as clients see it.
//
// Dataset: 250 devices x 40 interfaces x 7 metrics, 5-minute points for one UTC day (288 cycles)
// = 20.16 M lines, 70 000 series, generated in memory. It runs inside the compose network
// (pms-infra_default) next to ClickHouse and the service under test; bench/run.sh drives it.
//
//	httpbench reset   -db tsdb_bench [-drop]               drop and re-create (or only drop) the database
//	httpbench ingest  -url URL -mode stream|cycles [-c N]   post the dataset, measure throughput
//	httpbench settle  -db tsdb_bench                       OPTIMIZE FINAL, report storage
//	httpbench queries -url URL                             query suite: latency and result digests
//	httpbench compare -a URL -b URL                        same suite on two builds, one database: largest value difference
//	httpbench report  FILE...                              markdown tables from the JSON results
//
// With -containers a,b and /var/run/docker.sock mounted, ingest also reports the CPU seconds and peak
// memory of those containers during the run (Docker API, exact cumulative CPU counters).
package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"true-pms-online/service/tsdb/internal/config"
	"true-pms-online/service/tsdb/internal/store"
)

var metrics = []string{"in_octets", "out_octets", "in_rate", "out_rate", "in_bw", "out_bw", "in_err"}

const nDev, nIntf, nCycles = 250, 40, 288

var dayStart = (time.Now().Unix() - 2*86400) / 86400 * 86400 // a whole UTC day, 2 days ago

func ip(d int) string { return fmt.Sprintf("10.%d.%d.1", d/200, d%200) }

// cycles returns one body per 5-minute cycle (70 000 lines each).
func cycles() [][]byte {
	out := make([][]byte, nCycles)
	var wg sync.WaitGroup
	for c := 0; c < nCycles; c++ {
		wg.Add(1)
		go func(c int) {
			defer wg.Done()
			ts := strconv.FormatInt((dayStart+int64(c)*300)*1000, 10)
			b := make([]byte, 0, 70_000*60)
			for d := 0; d < nDev; d++ {
				for i := 0; i < nIntf; i++ {
					tags := "ip=" + ip(d) + " intf=" + strconv.Itoa(i)
					base := float64((d*40 + i) % 997)
					for k, m := range metrics {
						v := math.Round((base*float64(k+1)+50*math.Sin(float64(c+i)/12.0))*1000) / 1000
						b = append(b, m...)
						b = append(b, ' ')
						b = append(b, ts...)
						b = append(b, ' ')
						b = strconv.AppendFloat(b, v, 'f', -1, 64)
						b = append(b, ' ')
						b = append(b, tags...)
						b = append(b, '\n')
					}
				}
			}
			out[c] = b
		}(c)
	}
	wg.Wait()
	return out
}

// ---- docker stats ---------------------------------------------------------------------------

var docker = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", "/var/run/docker.sock")
}}}

type cstats struct {
	CPU struct {
		Usage struct {
			Total uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
	} `json:"cpu_stats"`
	Mem struct {
		Usage uint64            `json:"usage"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
}

func containerStats(name string) (*cstats, error) {
	resp, err := docker.Get("http://docker/containers/" + name + "/stats?stream=false&one-shot=true")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var s cstats
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		return nil, err
	}
	return &s, nil
}

// memWorking is usage minus page cache (what `docker stats` shows).
func (s *cstats) memWorking() uint64 {
	if f, ok := s.Mem.Stats["inactive_file"]; ok && f < s.Mem.Usage {
		return s.Mem.Usage - f
	}
	return s.Mem.Usage
}

type watch struct {
	names []string
	start map[string]uint64
	peak  map[string]uint64
	mu    sync.Mutex
	stop  chan struct{}
	done  chan struct{}
}

func startWatch(names []string) *watch {
	w := &watch{names: names, start: map[string]uint64{}, peak: map[string]uint64{}, stop: make(chan struct{}), done: make(chan struct{})}
	for _, n := range names {
		if s, err := containerStats(n); err == nil {
			w.start[n] = s.CPU.Usage.Total
			w.peak[n] = s.memWorking()
		}
	}
	go func() {
		defer close(w.done)
		t := time.NewTicker(250 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-w.stop:
				return
			case <-t.C:
				for _, n := range names {
					if s, err := containerStats(n); err == nil {
						w.mu.Lock()
						w.peak[n] = max(w.peak[n], s.memWorking())
						w.mu.Unlock()
					}
				}
			}
		}
	}()
	return w
}

type usage struct {
	CPUSeconds float64 `json:"cpu_s"`
	PeakMemMB  float64 `json:"peak_mem_mb"`
}

func (w *watch) finish() map[string]usage {
	close(w.stop)
	<-w.done
	out := map[string]usage{}
	for _, n := range w.names {
		s, err := containerStats(n)
		if err != nil {
			continue
		}
		out[n] = usage{CPUSeconds: round(float64(s.CPU.Usage.Total-w.start[n])/1e9, 1),
			PeakMemMB: round(float64(max(w.peak[n], s.memWorking()))/(1<<20), 0)}
	}
	return out
}

func round(f float64, d int) float64 {
	p := math.Pow(10, float64(d))
	return math.Round(f*p) / p
}

// ---- ingest ---------------------------------------------------------------------------------

type ingestResult struct {
	Label       string           `json:"label"`
	Mode        string           `json:"mode"`
	Concurrency int              `json:"concurrency"`
	Lines       int64            `json:"lines"`
	Stored      int64            `json:"stored"`
	Seconds     float64          `json:"seconds"`
	LinesPerS   float64          `json:"lines_per_s"`
	Reingest    float64          `json:"reingest_cycle_s,omitempty"`
	Usage       map[string]usage `json:"usage,omitempty"`
}

var client = &http.Client{Transport: &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 64, DisableCompression: true}}

func post(url string, body io.Reader, size int64) (int64, error) {
	req, _ := http.NewRequest("POST", url+"/api/ingest?details=false", body)
	req.ContentLength = size
	req.Header.Set("Content-Type", "text/plain")
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var r struct {
		Success int64
		Failed  int64
	}
	if err := json.Unmarshal(data, &r); err != nil || resp.StatusCode != 200 {
		return r.Success, fmt.Errorf("HTTP %d: %s", resp.StatusCode, data)
	}
	return r.Success, nil
}

func ingest(args []string) error {
	fs := flag.NewFlagSet("ingest", flag.ExitOnError)
	url := fs.String("url", "", "service base URL")
	mode := fs.String("mode", "stream", "stream: one request with every line; cycles: one request per 5-minute cycle")
	conc := fs.Int("c", 8, "concurrent requests (cycles mode)")
	label := fs.String("label", "", "name in the report")
	containers := fs.String("containers", "", "comma-separated containers to measure (needs the docker socket)")
	out := fs.String("out", "", "append the JSON result to this file")
	_ = fs.Parse(args)

	fmt.Fprintf(os.Stderr, "[%s] generating %d lines...\n", *label, nCycles*nDev*nIntf*len(metrics))
	bodies := cycles()
	var total int64
	for _, b := range bodies {
		total += int64(len(b))
	}
	lines := int64(nCycles * nDev * nIntf * len(metrics))

	var w *watch
	if *containers != "" {
		w = startWatch(strings.Split(*containers, ","))
	}
	var stored atomic.Int64
	t0 := time.Now()
	switch *mode {
	case "stream":
		readers := make([]io.Reader, len(bodies))
		for i, b := range bodies {
			readers[i] = bytes.NewReader(b)
		}
		n, err := post(*url, io.MultiReader(readers...), total)
		if err != nil {
			return err
		}
		stored.Add(n)
	case "cycles":
		next := atomic.Int64{}
		errc := make(chan error, *conc)
		var wg sync.WaitGroup
		for k := 0; k < *conc; k++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					i := next.Add(1) - 1
					if i >= int64(len(bodies)) {
						return
					}
					n, err := post(*url, bytes.NewReader(bodies[i]), int64(len(bodies[i])))
					if err != nil {
						errc <- err
						return
					}
					stored.Add(n)
				}
			}()
		}
		wg.Wait()
		close(errc)
		if err := <-errc; err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown mode %q", *mode)
	}
	dt := time.Since(t0).Seconds()
	res := ingestResult{Label: *label, Mode: *mode, Lines: lines, Stored: stored.Load(), Seconds: round(dt, 1),
		LinesPerS: math.Round(float64(stored.Load()) / dt)}
	if *mode == "cycles" {
		res.Concurrency = *conc
	}
	if w != nil {
		res.Usage = w.finish()
	}
	if res.Stored != lines {
		return fmt.Errorf("stored %d of %d lines", res.Stored, lines)
	}
	// Re-send one cycle that is already stored (a poller retry): idempotency cost.
	t1 := time.Now()
	if _, err := post(*url, bytes.NewReader(bodies[0]), int64(len(bodies[0]))); err != nil {
		return err
	}
	res.Reingest = round(time.Since(t1).Seconds(), 2)
	fmt.Fprintf(os.Stderr, "[%s] %s: %d lines in %.1fs = %.0f lines/s %v\n", *label, *mode, res.Stored, dt, res.LinesPerS, res.Usage)
	return appendJSON(*out, map[string]any{"ingest": res})
}

// ---- clickhouse helpers ---------------------------------------------------------------------

func openCH(db string) (*store.ClickHouse, error) {
	s, err := config.Load()
	if err != nil {
		return nil, err
	}
	s.QueryTimeoutS = 3600
	return store.OpenClickHouse(s, db)
}

func reset(args []string) error {
	fs := flag.NewFlagSet("reset", flag.ExitOnError)
	db := fs.String("db", "tsdb_bench", "database")
	dropOnly := fs.Bool("drop", false, "only drop the database")
	_ = fs.Parse(args)
	ch, err := openCH("default")
	if err != nil {
		return err
	}
	defer ch.Close()
	ctx := context.Background()
	if err := ch.Exec(ctx, "DROP DATABASE IF EXISTS "+*db+" SYNC"); err != nil || *dropOnly {
		return err
	}
	return ch.Migrate(ctx, *db, func(string) {})
}

func settle(args []string) error {
	fs := flag.NewFlagSet("settle", flag.ExitOnError)
	db := fs.String("db", "tsdb_bench", "database")
	label := fs.String("label", "", "name in the report")
	out := fs.String("out", "", "append the JSON result to this file")
	_ = fs.Parse(args)
	ch, err := openCH("default")
	if err != nil {
		return err
	}
	defer ch.Close()
	t := time.Now()
	if err := ch.Exec(context.Background(), "OPTIMIZE TABLE "+*db+".points FINAL"); err != nil {
		return err
	}
	opt := time.Since(t).Seconds()
	s, _ := config.Load()
	s.CHDatabase = *db
	st, err := (func() (*store.Stats, error) {
		c, err := store.OpenClickHouse(s, *db)
		if err != nil {
			return nil, err
		}
		defer c.Close()
		return c.Stats(context.Background())
	})()
	if err != nil {
		return err
	}
	res := map[string]any{"label": *label, "optimize_s": round(opt, 1), "rows": st.Rows, "disk_bytes": st.DiskBytes,
		"bytes_per_point": round(float64(st.DiskBytes)/float64(st.Rows), 2)}
	fmt.Fprintf(os.Stderr, "[%s] storage %v\n", *label, res)
	return appendJSON(*out, map[string]any{"storage": res})
}

// ---- queries --------------------------------------------------------------------------------

type q = map[string]any

func suite() []struct {
	name string
	sub  q
} {
	t := func(kv ...string) q {
		m := q{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	return []struct {
		name string
		sub  q
	}{
		{"1 series, raw (288 pts)", q{"metric": "in_bw", "aggregator": "sum", "tags": t("ip", ip(7), "intf", "3"), "explicitTags": true}},
		{"1 series, 1h-avg", q{"metric": "in_bw", "aggregator": "sum", "downsample": "1h-avg", "tags": t("ip", ip(7), "intf", "3"), "explicitTags": true}},
		{"1 device, 40 series grouped, 5m-sum", q{"metric": "in_bw", "aggregator": "sum", "downsample": "5m-sum", "tags": t("ip", ip(7), "intf", "*")}},
		{"1 device total (40 summed), 1h-sum", q{"metric": "in_bw", "aggregator": "sum", "downsample": "1h-sum", "tags": t("ip", ip(7))}},
		{"1 device, p95 per intf, 1h", q{"metric": "in_bw", "aggregator": "sum", "downsample": "1h-p95", "tags": t("ip", ip(7), "intf", "*")}},
		{"1 device, fill zero (service-side agg), 5m-avg", q{"metric": "in_bw", "aggregator": "sum", "downsample": "5m-avg-zero", "tags": t("ip", ip(7), "intf", "*")}},
		{"10 devices regexp, per device, 1h-max", q{"metric": "in_bw", "aggregator": "max", "downsample": "1h-max",
			"filters": []any{q{"type": "regexp", "tagk": "ip", "filter": `^10\.0\.1[0-9]\.1$`, "groupBy": true}}}},
		{"whole metric total (10k series), 1h-sum", q{"metric": "in_bw", "aggregator": "sum", "downsample": "1h-sum"}},
		{"whole metric, every series (none), 1d-avg", q{"metric": "in_bw", "aggregator": "none", "downsample": "1d-avg"}},
		{"whole metric total, raw 5m (no downsample)", q{"metric": "in_bw", "aggregator": "sum"}},
	}
}

func runQuery(url string, sub q) ([]byte, error) {
	body, _ := json.Marshal(q{"start": dayStart, "end": dayStart + 86400 - 1, "queries": []any{sub}})
	resp, err := client.Post(url+"/api/query", "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d: %.300s", resp.StatusCode, data)
	}
	return data, err
}

// digest of the results, values rounded to 6 significant decimals, independent of key order.
func digest(data []byte) (string, int, int) {
	var res []struct {
		Tags          map[string]string
		AggregateTags []string
		Dps           map[string]*float64
	}
	_ = json.Unmarshal(data, &res)
	var norm []string
	pts := 0
	for _, r := range res {
		keys := make([]string, 0, len(r.Dps))
		for k := range r.Dps {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		tk := make([]string, 0, len(r.Tags))
		for k, v := range r.Tags {
			tk = append(tk, k+"="+v)
		}
		sort.Strings(tk)
		b.WriteString(strings.Join(tk, ",") + "|" + strings.Join(r.AggregateTags, ",") + "|")
		for _, k := range keys {
			v := "null"
			if p := r.Dps[k]; p != nil {
				v = strconv.FormatFloat(round(*p, 6), 'g', -1, 64)
			}
			b.WriteString(k + ":" + v + ";")
		}
		norm = append(norm, b.String())
		pts += len(r.Dps)
	}
	sort.Strings(norm)
	h := sha1.Sum([]byte(strings.Join(norm, "\n")))
	return hex.EncodeToString(h[:6]), len(res), pts
}

func queries(args []string) error {
	fs := flag.NewFlagSet("queries", flag.ExitOnError)
	url := fs.String("url", "", "service base URL")
	label := fs.String("label", "", "name in the report")
	reps := fs.Int("reps", 15, "warm repetitions per query")
	out := fs.String("out", "", "append the JSON result to this file")
	_ = fs.Parse(args)
	results := []map[string]any{}
	for _, s := range suite() {
		t := time.Now()
		data, err := runQuery(*url, s.sub)
		if err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
		first := time.Since(t).Seconds() * 1000
		times := make([]float64, *reps)
		for i := range times {
			t := time.Now()
			if _, err := runQuery(*url, s.sub); err != nil {
				return err
			}
			times[i] = time.Since(t).Seconds() * 1000
		}
		sort.Float64s(times)
		dg, groups, pts := digest(data)
		r := map[string]any{"name": s.name, "first_ms": round(first, 1), "median_ms": round(times[len(times)/2], 1),
			"p95_ms": round(times[int(math.Ceil(float64(len(times))*0.95))-1], 1), "groups": groups, "points": pts,
			"digest": dg, "bytes": len(data)}
		results = append(results, r)
		fmt.Fprintf(os.Stderr, "[%s] %s: median %.1f ms (%d groups, %d pts, %s)\n", *label, s.name, r["median_ms"], groups, pts, dg)
	}
	// 32 single-series dashboard queries at once
	t := time.Now()
	var wg sync.WaitGroup
	var firstErr atomic.Value
	for d := 0; d < 32; d++ {
		wg.Add(1)
		go func(d int) {
			defer wg.Done()
			_, err := runQuery(*url, q{"metric": "in_bw", "aggregator": "sum", "downsample": "5m-avg",
				"tags": q{"ip": ip(d), "intf": strconv.Itoa(d % 40)}, "explicitTags": true})
			if err != nil {
				firstErr.Store(err)
			}
		}(d)
	}
	wg.Wait()
	if e := firstErr.Load(); e != nil {
		return e.(error)
	}
	conc := round(time.Since(t).Seconds()*1000, 1)
	return appendJSON(*out, map[string]any{"queries": map[string]any{"label": *label, "results": results, "concurrent_32_ms": conc}})
}

// compare runs the suite on two services (same database) and reports, per query, whether the groups
// and timestamps are identical and the largest relative difference between values.
func compare(args []string) error {
	fs := flag.NewFlagSet("compare", flag.ExitOnError)
	a := fs.String("a", "", "first service URL")
	b := fs.String("b", "", "second service URL")
	out := fs.String("out", "", "append the JSON result to this file")
	_ = fs.Parse(args)
	type res = []struct {
		Tags          map[string]string
		AggregateTags []string
		Dps           map[string]*float64
	}
	key := func(r struct {
		Tags          map[string]string
		AggregateTags []string
		Dps           map[string]*float64
	}) string {
		tk := make([]string, 0, len(r.Tags))
		for k, v := range r.Tags {
			tk = append(tk, k+"="+v)
		}
		sort.Strings(tk)
		return strings.Join(tk, ",") + "|" + strings.Join(r.AggregateTags, ",")
	}
	var rows []map[string]any
	for _, s := range suite() {
		da, err := runQuery(*a, s.sub)
		if err != nil {
			return err
		}
		db, err := runQuery(*b, s.sub)
		if err != nil {
			return err
		}
		var ra, rb res
		_ = json.Unmarshal(da, &ra)
		_ = json.Unmarshal(db, &rb)
		same := len(ra) == len(rb)
		maxRel := 0.0
		idx := map[string]int{}
		for i, r := range rb {
			idx[key(r)] = i
		}
		for _, r := range ra {
			j, ok := idx[key(r)]
			if !ok || len(r.Dps) != len(rb[j].Dps) {
				same = false
				continue
			}
			for ts, va := range r.Dps {
				vb, ok := rb[j].Dps[ts]
				switch {
				case !ok || (va == nil) != (vb == nil):
					same = false
				case va != nil && *va != *vb:
					d := math.Abs(*va-*vb) / math.Max(math.Abs(*va), math.Abs(*vb))
					maxRel = math.Max(maxRel, d)
				}
			}
		}
		rows = append(rows, map[string]any{"name": s.name, "same_shape": same, "max_rel_diff": maxRel, "identical": same && maxRel == 0})
		fmt.Fprintf(os.Stderr, "%-50s same groups/timestamps: %-5v  max relative value difference: %.2g\n", s.name, same, maxRel)
		if !same || maxRel > 1e-9 {
			return fmt.Errorf("%s: results differ", s.name)
		}
	}
	return appendJSON(*out, map[string]any{"compare": rows})
}

// ---- output ---------------------------------------------------------------------------------

func appendJSON(path string, v any) error {
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	b, _ := json.Marshal(v)
	_, err = f.Write(append(b, '\n'))
	return err
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: httpbench reset|ingest|settle|queries|report ...")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "reset":
		err = reset(os.Args[2:])
	case "ingest":
		err = ingest(os.Args[2:])
	case "settle":
		err = settle(os.Args[2:])
	case "queries":
		err = queries(os.Args[2:])
	case "compare":
		err = compare(os.Args[2:])
	case "report":
		err = report(os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "httpbench:", err)
		os.Exit(1)
	}
}
