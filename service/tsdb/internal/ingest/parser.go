// Package ingest parses OpenTSDB line format and writes it to storage in columnar batches.
//
// The canonical series form and xxh3 series ids must never change: they are the keys of the data
// already stored (see TestSeriesIDsStable).
package ingest

import (
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
	"unsafe"

	"true-pms-online/service/tsdb/internal/jsonw"
)

const (
	MsThreshold = 9_999_999_999     // above this a timestamp is in milliseconds
	MaxTsMs     = 9_999_999_999_999 // 13 digits
	cacheMax    = 200_000           // validated metric names / tag strings kept per request
)

// LineError is a rejected line; its text goes into the ingest response.
type LineError struct{ Msg string }

func (e *LineError) Error() string { return e.Msg }

func lineErr(msg string) error { return &LineError{msg} }

// ---- names ----------------------------------------------------------------------------------

var asciiName [128]bool

func init() {
	for c := 0; c < 128; c++ {
		asciiName[c] = c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '-' || c == '_' || c == '.' || c == '/'
	}
}

// ValidName: OpenTSDB's charset [A-Za-z0-9-_./] plus Unicode letters, numbers and combining marks
// (Python: \w plus category M*, e.g. Thai vowels and tone marks).
func ValidName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if !asciiName[c] {
				return false
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			return false
		}
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r) {
			return false
		}
		i += size
	}
	return true
}

// ---- whitespace (Python str.isspace) ---------------------------------------------------------

var asciiSpace [128]bool

func init() {
	for _, c := range []byte{' ', '\t', '\n', '\v', '\f', '\r', 0x1c, 0x1d, 0x1e, 0x1f} {
		asciiSpace[c] = true
	}
}

// spaceAt reports whether a whitespace character starts at b[i], and its byte length.
func spaceAt(b []byte, i int) (bool, int) {
	c := b[i]
	if c < utf8.RuneSelf {
		return asciiSpace[c], 1
	}
	r, size := utf8.DecodeRune(b[i:])
	return r != utf8.RuneError && unicode.IsSpace(r), size
}

// TrimSpace strips leading and trailing whitespace (Python str.strip()).
func TrimSpace(b []byte) []byte {
	for len(b) > 0 {
		if b[0] < utf8.RuneSelf {
			if !asciiSpace[b[0]] {
				break
			}
			b = b[1:]
			continue
		}
		sp, n := spaceAt(b, 0)
		if !sp {
			break
		}
		b = b[n:]
	}
	for len(b) > 0 {
		c := b[len(b)-1]
		if c < utf8.RuneSelf {
			if !asciiSpace[c] {
				break
			}
			b = b[:len(b)-1]
			continue
		}
		r, size := utf8.DecodeLastRune(b)
		if r == utf8.RuneError || !unicode.IsSpace(r) {
			break
		}
		b = b[:len(b)-size]
	}
	return b
}

// nextField returns the field starting at i (after skipping whitespace) and the index after it.
func nextField(b []byte, i int) (start, end int) {
	for i < len(b) {
		sp, n := spaceAt(b, i)
		if !sp {
			break
		}
		i += n
	}
	start = i
	for i < len(b) {
		sp, n := spaceAt(b, i)
		if sp {
			break
		}
		i += n
	}
	return start, i
}

func skipSpace(b []byte, i int) int {
	for i < len(b) {
		sp, n := spaceAt(b, i)
		if !sp {
			break
		}
		i += n
	}
	return i
}

// ---- tags -----------------------------------------------------------------------------------

// TagSet is one validated tag string, e.g. "ip=10.0.0.1 intf=2".
type TagSet struct {
	Keys []string // sorted
	Vals []string
	Tail string // canonical tail: "k1=v1\x00k2=v2", keys sorted
	memo []memo // series ids of (metric, this tag set) seen in this request
}

type memo struct {
	metric string
	sid    uint64
	gen    uint64 // batch generation in which the series was last checked against the cache
}

// Map returns the tags as a map (for the series row).
func (t *TagSet) Map() map[string]string {
	m := make(map[string]string, len(t.Keys))
	for i, k := range t.Keys {
		m[k] = t.Vals[i]
	}
	return m
}

func parseTags(s string, maxTags int) (*TagSet, error) {
	b := unsafe.Slice(unsafe.StringData(s), len(s))
	var parts []string
	for i := 0; ; {
		st, en := nextField(b, i)
		if st == en {
			break
		}
		parts = append(parts, s[st:en])
		i = en
	}
	if len(parts) > maxTags {
		return nil, lineErr("too many tags (" + strconv.Itoa(len(parts)) + " > " + strconv.Itoa(maxTags) + ")")
	}
	type kv struct{ k, v string }
	tags := make([]kv, 0, len(parts))
	for _, p := range parts {
		k, v, ok := strings.Cut(p, "=")
		if !ok || k == "" || v == "" {
			return nil, lineErr("invalid tag " + jsonw.Repr(p) + ", expected tagk=tagv")
		}
		if !ValidName(k) || !ValidName(v) {
			return nil, lineErr("invalid characters in tag " + jsonw.Repr(p))
		}
		for _, t := range tags {
			if t.k == k {
				return nil, lineErr("duplicate tag key " + jsonw.Repr(k))
			}
		}
		tags = append(tags, kv{k, v})
	}
	sort.Slice(tags, func(i, j int) bool { return tags[i].k < tags[j].k })
	ts := &TagSet{Keys: make([]string, len(tags)), Vals: make([]string, len(tags))}
	var tail strings.Builder
	for i, t := range tags {
		ts.Keys[i], ts.Vals[i] = t.k, t.v
		if i > 0 {
			tail.WriteByte(0)
		}
		tail.WriteString(t.k)
		tail.WriteByte('=')
		tail.WriteString(t.v)
	}
	ts.Tail = tail.String()
	return ts, nil
}

// ---- lines ----------------------------------------------------------------------------------

// Parser parses the lines of one request. Pollers repeat the same tag string for every metric of an
// interface, so validated tag strings and metric names are cached (bounded).
type Parser struct {
	MinMs, MaxMs int64
	MaxTags      int
	metrics      map[string]string
	tags         map[string]*TagSet
}

func NewParser(minMs, maxMs int64, maxTags int) *Parser {
	return &Parser{MinMs: minMs, MaxMs: maxMs, MaxTags: maxTags,
		metrics: make(map[string]string, 64), tags: make(map[string]*TagSet, 1024)}
}

var errFields = errors.New("expected '<metric> <timestamp> <value> <tagk=tagv> ...'")

// Parse parses one stripped, non-empty, non-comment line.
func (p *Parser) Parse(line []byte) (metric string, tags *TagSet, tsMs int64, value float64, err error) {
	ms, me := nextField(line, 0)
	ts, te := nextField(line, me)
	vs, ve := nextField(line, te)
	if ve == vs || me == ms || te == ts {
		return "", nil, 0, 0, lineErr(errFields.Error())
	}
	rest := skipSpace(line, ve)
	if rest >= len(line) {
		return "", nil, 0, 0, lineErr("at least one tag is required")
	}

	mb := line[ms:me]
	metric, ok := p.metrics[string(mb)]
	if !ok {
		m := string(mb)
		if !ValidName(m) {
			return "", nil, 0, 0, lineErr("invalid metric name " + jsonw.Repr(m))
		}
		if len(p.metrics) >= cacheMax {
			clear(p.metrics)
		}
		p.metrics[m] = m
		metric = m
	}

	tsb := line[ts:te]
	var n int64
	for _, c := range tsb {
		if c < '0' || c > '9' {
			return "", nil, 0, 0, lineErr("invalid timestamp " + jsonw.Repr(string(tsb)))
		}
		n = n*10 + int64(c-'0')
		if n > MaxTsMs {
			return "", nil, 0, 0, lineErr("invalid timestamp " + jsonw.Repr(string(tsb)))
		}
	}
	tsMs = n
	if n <= MsThreshold {
		tsMs = n * 1000
	}
	if tsMs > MaxTsMs {
		return "", nil, 0, 0, lineErr("invalid timestamp " + jsonw.Repr(string(tsb)))
	}
	if tsMs > p.MaxMs {
		return "", nil, 0, 0, lineErr("timestamp is in the future")
	}
	if tsMs < p.MinMs {
		return "", nil, 0, 0, lineErr("timestamp is older than the retention period")
	}

	value, err = parseValue(line[vs:ve])
	if err != nil {
		return "", nil, 0, 0, err
	}

	tb := line[rest:]
	tags, ok = p.tags[string(tb)]
	if !ok {
		key := string(tb)
		tags, err = parseTags(key, p.MaxTags) // errors are not cached
		if err != nil {
			return "", nil, 0, 0, err
		}
		if len(p.tags) >= cacheMax {
			clear(p.tags)
		}
		p.tags[key] = tags
	}
	return metric, tags, tsMs, value, nil
}

// parseValue accepts what Python float() accepts (decimal, exponent, inf/nan words) minus "_".
func parseValue(b []byte) (float64, error) {
	for _, c := range b {
		// float() rejects hex literals, Go's ParseFloat would accept them; "_" is rejected explicitly.
		if c == '_' || c == 'x' || c == 'X' || c == 'p' || c == 'P' {
			return 0, lineErr("value is not a number: " + jsonw.Repr(jsonw.ValidUTF8(b)))
		}
	}
	s := unsafe.String(unsafe.SliceData(b), len(b))
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		var ne *strconv.NumError
		if errors.As(err, &ne) && ne.Err == strconv.ErrRange {
			if math.IsInf(v, 0) {
				return 0, lineErr("value must be finite (NaN and Inf are not accepted)")
			}
			return v, nil // underflow: Python gives 0.0 or a denormal
		}
		return 0, lineErr("value is not a number: " + jsonw.Repr(jsonw.ValidUTF8(b)))
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, lineErr("value must be finite (NaN and Inf are not accepted)")
	}
	return v, nil
}

// Canonical is the stable text form of a series: metric, then tags sorted by key, NUL-separated.
func Canonical(metric string, tags *TagSet) string {
	if tags.Tail == "" {
		return metric
	}
	return metric + "\x00" + tags.Tail
}
