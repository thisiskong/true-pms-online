package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// report prints markdown tables from the JSON lines that ingest, settle and queries appended.
func report(files []string) error {
	var ingests []ingestResult
	type qrun struct {
		Label   string
		Results []map[string]any
		Conc    float64 `json:"concurrent_32_ms"`
	}
	var qruns []qrun
	var storage []map[string]any
	for _, f := range files {
		fh, err := os.Open(f)
		if err != nil {
			return err
		}
		sc := bufio.NewScanner(fh)
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		for sc.Scan() {
			var rec struct {
				Ingest  *ingestResult
				Queries *qrun
				Storage map[string]any
			}
			if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
				continue
			}
			switch {
			case rec.Ingest != nil:
				ingests = append(ingests, *rec.Ingest)
			case rec.Queries != nil:
				qruns = append(qruns, *rec.Queries)
			case rec.Storage != nil:
				storage = append(storage, rec.Storage)
			}
		}
		fh.Close()
	}

	fmt.Println("### Ingest (20.16 M lines, 70 000 series)")
	fmt.Println()
	fmt.Println("| Service | Mode | Seconds | Lines/s | Service CPU-s | Lines per CPU-s | Service peak MB | ClickHouse CPU-s | Re-send 1 cycle (s) |")
	fmt.Println("|---|---|---:|---:|---:|---:|---:|---:|---:|")
	for _, r := range ingests {
		mode := "1 request (stream)"
		if r.Mode == "cycles" {
			mode = fmt.Sprintf("288 requests, %d concurrent", r.Concurrency)
		}
		var svc, ch usage
		for name, u := range r.Usage {
			if strings.Contains(name, "clickhouse") {
				ch = u
			} else {
				svc = u
			}
		}
		perCPU := "—"
		if svc.CPUSeconds > 0 {
			perCPU = fmt.Sprintf("%.0f k", float64(r.Stored)/svc.CPUSeconds/1000)
		}
		fmt.Printf("| %s | %s | %.1f | **%.0f k** | %.1f | %s | %.0f | %.1f | %.2f |\n", r.Label, mode, r.Seconds,
			r.LinesPerS/1000, svc.CPUSeconds, perCPU, svc.PeakMemMB, ch.CPUSeconds, r.Reingest)
	}
	if len(storage) > 0 {
		fmt.Println()
		fmt.Println("### Storage after OPTIMIZE FINAL")
		fmt.Println()
		fmt.Println("| Written by | Rows | Disk | Bytes/point |")
		fmt.Println("|---|---:|---:|---:|")
		for _, s := range storage {
			fmt.Printf("| %v | %.0f | %.1f MB | %v |\n", s["label"], s["rows"], s["disk_bytes"].(float64)/(1<<20), s["bytes_per_point"])
		}
	}
	if len(qruns) > 0 {
		fmt.Println()
		fmt.Println("### Queries (median / p95 ms over 15 warm runs; digest = result fingerprint)")
		fmt.Println()
		head := "| Query | Result |"
		sep := "|---|---|"
		for _, q := range qruns {
			head += " " + q.Label + " median | p95 | digest |"
			sep += "---:|---:|---|"
		}
		fmt.Println(head)
		fmt.Println(sep)
		for i, r := range qruns[0].Results {
			line := fmt.Sprintf("| %v | %v × %v |", r["name"], r["groups"], int(r["points"].(float64))/max(1, int(r["groups"].(float64))))
			for _, q := range qruns {
				if i < len(q.Results) {
					x := q.Results[i]
					line += fmt.Sprintf(" %v | %v | `%v` |", x["median_ms"], x["p95_ms"], x["digest"])
				}
			}
			fmt.Println(line)
		}
		line := "| 32 concurrent single-series queries (wall ms) | |"
		for _, q := range qruns {
			line += fmt.Sprintf(" %v | | |", q.Conc)
		}
		fmt.Println(line)
	}
	return nil
}
