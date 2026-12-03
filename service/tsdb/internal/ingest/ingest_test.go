package ingest

import (
	"bufio"
	"context"
	"os"
	"strconv"
	"strings"
	"testing"

	"true-pms-online/service/tsdb/internal/config"
)

const lo, hi = int64(0), int64(MaxTsMs)

func parse(t *testing.T, line string, maxTags int) (string, *TagSet, int64, float64, error) {
	t.Helper()
	return NewParser(lo, hi, maxTags).Parse([]byte(line))
}

// Series ids are the keys of stored data: if they changed, every series would be split in two.
// testdata/series_ids.tsv holds 1000 canonical forms and ids from the original (Python) service.
func TestSeriesIDsStable(t *testing.T) {
	f, err := os.Open("../../testdata/series_ids.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	p := NewParser(lo, hi, 8)
	n := 0
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "#") {
			continue
		}
		cols := strings.Split(sc.Text(), "\t")
		want, _ := strconv.ParseUint(cols[2], 10, 64)
		metric, tags, _, _, err := p.Parse([]byte(cols[0]))
		if err != nil {
			t.Fatalf("%q: %v", cols[0], err)
		}
		canon := Canonical(metric, tags)
		if got := strings.ReplaceAll(canon, "\x00", "|"); got != cols[1] {
			t.Fatalf("canonical %q: got %q want %q", cols[0], got, cols[1])
		}
		if got := SeriesID([]byte(canon)); got != want {
			t.Fatalf("series id %q: got %d want %d", cols[0], got, want)
		}
		n++
	}
	if n != 1000 {
		t.Fatalf("checked %d ids, want 1000", n)
	}
}

func TestParseLine(t *testing.T) {
	m, tags, ts, v, err := parse(t, "in_bw 1795626000000 0.506805440000000 ip=10.177.152.19 intf=73", 8)
	if err != nil || m != "in_bw" || ts != 1795626000000 || v != 0.50680544 {
		t.Fatal(m, ts, v, err)
	}
	if got := tags.Map(); got["ip"] != "10.177.152.19" || got["intf"] != "73" || len(got) != 2 {
		t.Fatal(got)
	}
	if _, _, ts, _, _ := parse(t, "m 1795626000 1 a=b", 8); ts != 1795626000000 {
		t.Fatal("seconds not converted", ts)
	}
	if _, _, _, v, _ := parse(t, "m 1795626000 -1.5e3 a=b", 8); v != -1500 {
		t.Fatal(v)
	}
	if _, tags, _, _, _ := parse(t, "m 1795626000 1 site=กรุงเทพ", 8); tags.Map()["site"] != "กรุงเทพ" {
		t.Fatal("unicode tag")
	}
	// tabs and repeated spaces separate fields like Python str.split()
	if _, tags, _, _, err := parse(t, "m\t1795626000  1 \t a=b   c=d", 8); err != nil || len(tags.Keys) != 2 {
		t.Fatal(err)
	}
}

func TestCanonicalIgnoresTagOrder(t *testing.T) {
	ma, a, _, _, _ := parse(t, "m 1795626000 1 ip=1 intf=2", 8)
	mb, b, _, _, _ := parse(t, "m 1795626000 1 intf=2 ip=1", 8)
	if Canonical(ma, a) != Canonical(mb, b) || Canonical(ma, a) != "m\x00intf=2\x00ip=1" {
		t.Fatal(Canonical(ma, a), Canonical(mb, b))
	}
}

func TestRejected(t *testing.T) {
	cases := []struct{ line, msg string }{
		{"m 1795626000", "expected"},
		{"m 1795626000 1", "at least one tag"},
		{"m 17956x6000 1 a=b", "invalid timestamp"},
		{"m -1795626000 1 a=b", "invalid timestamp"},
		{"m 99999999999999 1 a=b", "invalid timestamp"},
		{"m 1795626000 abc a=b", "not a number"},
		{"m 1795626000 1_0 a=b", "not a number"},
		{"m 1795626000 0x10 a=b", "not a number"},
		{"m 1795626000 nan a=b", "finite"},
		{"m 1795626000 inf a=b", "finite"},
		{"m 1795626000 1e999 a=b", "finite"},
		{"m 1795626000 1 a", "invalid tag"},
		{"m 1795626000 1 a=", "invalid tag"},
		{"m 1795626000 1 =b", "invalid tag"},
		{"m 1795626000 1 a=b a=c", "duplicate"},
		{"m 1795626000 1 a=b,c", "invalid characters"},
		{"bad,metric 1795626000 1 a=b", "invalid metric"},
	}
	for _, c := range cases {
		_, _, _, _, err := parse(t, c.line, 8)
		if err == nil || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%q: got %v, want %q", c.line, err, c.msg)
		}
	}
	// Python repr() quoting in messages
	_, _, _, _, err := parse(t, "m 1795626000 abc a=b", 8)
	if err.Error() != "value is not a number: 'abc'" {
		t.Error(err)
	}
	_, _, _, _, err = parse(t, "m 1795626000 1 it's=x", 8)
	if err.Error() != `invalid characters in tag "it's=x"` {
		t.Error(err)
	}
	if _, _, _, _, err := parse(t, "m 1795626000 1 a=1 b=2 c=3", 2); err == nil || err.Error() != "too many tags (3 > 2)" {
		t.Error(err)
	}
}

func TestTimeWindow(t *testing.T) {
	if _, _, _, _, err := NewParser(0, 1795625999999, 8).Parse([]byte("m 1795626000 1 a=b")); err == nil || err.Error() != "timestamp is in the future" {
		t.Error(err)
	}
	if _, _, _, _, err := NewParser(1795626000001, hi, 8).Parse([]byte("m 1795626000 1 a=b")); err == nil || err.Error() != "timestamp is older than the retention period" {
		t.Error(err)
	}
}

func TestBatchRegistersEachSeriesOncePerBatch(t *testing.T) {
	cache := NewSeriesCache(1000)
	p := NewParser(lo, hi, 8)
	b := NewBatch(cache, 10)
	add := func(line string) error {
		m, tags, ts, v, err := p.Parse([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		return b.Add(m, tags, ts, v)
	}
	_ = add("m 1795626000 1 ip=1 intf=2")
	_ = add("m 1795626300 1 ip=1 intf=2")
	_ = add("m 1795626000 1 ip=1 intf=3")
	if b.Len() != 3 || len(b.newSeries) != 2 {
		t.Fatal(b.Len(), len(b.newSeries))
	}
	_, series := b.take(newColumns(10))
	cache.AddAll(series) // written successfully
	_ = add("m 1795626600 1 ip=1 intf=2")
	if len(b.newSeries) != 0 {
		t.Fatal("known series registered again")
	}
}

func TestBatchDetectsCollision(t *testing.T) {
	cache := NewSeriesCache(1000)
	p := NewParser(lo, hi, 8)
	m, tags, ts, v, _ := p.Parse([]byte("m 1795626000 1 ip=1"))
	sid := SeriesID([]byte(Canonical(m, tags)))
	cache.AddAll(map[uint64]NewSeries{sid: {Canonical: "something else"}})
	if err := NewBatch(cache, 10).Add(m, tags, ts, v); err != ErrCollision {
		t.Fatal(err)
	}
}

func TestChunksByDay(t *testing.T) {
	c := newColumns(120)
	for day := int64(0); day < 120; day++ {
		c.Metric = append(c.Metric, "m")
		c.SeriesID = append(c.SeriesID, 1)
		c.Ts = append(c.Ts, (1700000000+day*86400)*1000)
		c.Value = append(c.Value, float64(day))
	}
	chunks := ChunksByDay(c)
	if len(chunks) != 3 {
		t.Fatal(len(chunks))
	}
	total := 0
	for _, ch := range chunks {
		total += ch.Len()
		first, last := ch.Ts[0]/DayMs, ch.Ts[len(ch.Ts)-1]/DayMs
		if last-first >= MaxDaysPerInsert {
			t.Fatal("chunk spans", last-first+1, "days")
		}
	}
	if total != 120 {
		t.Fatal(total)
	}
}

// ---- pipeline -------------------------------------------------------------------------------

type memWriter struct {
	series map[uint64]NewSeries
	points int
	fail   bool
}

func (w *memWriter) Write(_ context.Context, series map[uint64]NewSeries, cols *Columns) error {
	if w.fail {
		return context.DeadlineExceeded
	}
	for k, v := range series {
		w.series[k] = v
	}
	w.points += cols.Len()
	return nil
}

func testSettings() *config.Settings {
	return &config.Settings{MaxRetentionDays: 400, FutureToleranceS: 600, MaxTags: 8, MaxBody: 1 << 30,
		BatchRows: 3, SeriesCache: 1000, MaxErrors: 100}
}

func TestRunCountsAndErrors(t *testing.T) {
	ts := strconv.FormatInt((nowS()-3600)*1000, 10)
	body := strings.Join([]string{
		"in_bw " + ts + " 1 ip=1 intf=2",
		"",
		"# comment",
		"in_bw " + ts + " abc ip=1 intf=2",
		"in_bw " + ts + " 2 ip=1 intf=3",
		"  in_bw " + ts + " 3 ip=1 intf=4  \r",
		"in_bw " + ts + " 4 ip=1 intf=5",
		"in_bw " + ts + " 5 ip=1",
	}, "\n")
	w := &memWriter{series: map[uint64]NewSeries{}}
	res := &Result{}
	if err := Run(context.Background(), strings.NewReader(body), w, testSettings(), NewSeriesCache(1000), res); err != nil {
		t.Fatal(err)
	}
	if res.Success != 5 || res.Failed != 1 || w.points != 5 || len(w.series) != 5 {
		t.Fatalf("%+v points=%d series=%d", res, w.points, len(w.series))
	}
	if res.Errors[0].Line != 4 || res.Errors[0].Error != "value is not a number: 'abc'" {
		t.Fatalf("%+v", res.Errors)
	}
}

func TestRunStorageFailure(t *testing.T) {
	ts := strconv.FormatInt((nowS()-3600)*1000, 10)
	var lines []string
	for i := 0; i < 10; i++ {
		lines = append(lines, "m "+ts+" 1 a="+strconv.Itoa(i))
	}
	res := &Result{}
	err := Run(context.Background(), strings.NewReader(strings.Join(lines, "\n")), &memWriter{fail: true},
		testSettings(), NewSeriesCache(1000), res)
	if _, ok := err.(*StorageError); !ok || res.Success != 0 {
		t.Fatal(err, res.Success)
	}
}

func TestRunBodyTooLarge(t *testing.T) {
	s := testSettings()
	s.MaxBody = 10
	err := Run(context.Background(), strings.NewReader(strings.Repeat("x", 100)), &memWriter{series: map[uint64]NewSeries{}},
		s, NewSeriesCache(10), &Result{})
	if err != ErrBodyTooLarge {
		t.Fatal(err)
	}
}

func nowS() int64 { return int64(today()) * 86400 }
