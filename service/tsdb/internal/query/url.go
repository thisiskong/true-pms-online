package query

import (
	"regexp"
	"strings"

	"true-pms-online/service/tsdb/internal/jsonw"
)

// OpenTSDB URL query syntax for GET /api/query:
//
//	m=<aggregator>:[rate[{...}]:][<downsample>:][explicit_tags:]<metric>[{<group-by filters>}][{<other filters>}]
//
// A filter is `tagk=value` (same rules as the JSON `tags` map) or `tagk=type(value)`, e.g.
// `intf=literal_or(1|2)`, `host=wildcard(ab*)`, `ip=regexp(^10\.)`, `ip=not_literal_or(10.0.0.1)`.

var funcRE = regexp.MustCompile(`(?s)^([a-z_]+)\((.*)\)$`)
var bracesRE = regexp.MustCompile(`(?s)^\{(.*?)\}(?:\{(.*)\})?$`)

// splitTop splits on sep outside parentheses and braces (regexps may contain commas and colons).
func splitTop(s string, sep rune) []string {
	var out []string
	depth := 0
	var cur strings.Builder
	for _, ch := range s {
		switch ch {
		case '(', '{':
			depth++
		case ')', '}':
			depth--
		}
		if ch == sep && depth == 0 {
			out = append(out, cur.String())
			cur.Reset()
		} else {
			cur.WriteRune(ch)
		}
	}
	return append(out, cur.String())
}

func parseURLFilters(body string, groupBy bool, m string) (Tags, []FilterIn, error) {
	var tags Tags
	var filters []FilterIn
	if strings.TrimSpace(body) == "" {
		return tags, filters, nil
	}
	for _, part := range splitTop(body, ',') {
		k, v, sep := strings.Cut(part, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !sep || k == "" || v == "" {
			return tags, nil, qerr("invalid tag filter " + jsonw.Repr(part) + " in m=" + jsonw.Repr(m))
		}
		if fm := funcRE.FindStringSubmatch(v); fm != nil {
			filters = append(filters, FilterIn{Type: fm[1], Tagk: k, Filter: fm[2], GroupBy: groupBy})
		} else if groupBy {
			tags.Set(k, v)
		} else {
			typ := "literal_or"
			if strings.Contains(v, "*") {
				typ = "wildcard"
			}
			filters = append(filters, FilterIn{Type: typ, Tagk: k, Filter: v, GroupBy: false})
		}
	}
	return tags, filters, nil
}

// ParseM parses one m= parameter into a sub-query.
func ParseM(m string) (SubQueryIn, error) {
	head, braces := m, ""
	if i := strings.IndexByte(m, '{'); i >= 0 {
		head, braces = m[:i], m[i:]
	}
	parts := strings.Split(head, ":")
	if len(parts) < 2 || parts[0] == "" || parts[len(parts)-1] == "" {
		return SubQueryIn{}, qerr("invalid m=" + jsonw.Repr(m) +
			", expected '<aggregator>:[<downsample>:][explicit_tags:]<metric>{...}'")
	}
	q := SubQueryIn{Aggregator: parts[0], Metric: parts[len(parts)-1]}
	for _, mod := range parts[1 : len(parts)-1] {
		switch {
		case mod == "explicit_tags":
			q.ExplicitTags = true
		case strings.HasPrefix(mod, "rate"):
			q.Rate = true
		case q.Downsample == nil && strings.Contains(mod, "-"):
			ds := mod
			q.Downsample = &ds
		default:
			return SubQueryIn{}, qerr("invalid option " + jsonw.Repr(mod) + " in m=" + jsonw.Repr(m))
		}
	}
	if braces != "" {
		g := bracesRE.FindStringSubmatchIndex(braces)
		if g == nil {
			return SubQueryIn{}, qerr("invalid tag filters in m=" + jsonw.Repr(m))
		}
		tags, filters, err := parseURLFilters(braces[g[2]:g[3]], true, m)
		if err != nil {
			return SubQueryIn{}, err
		}
		if g[4] >= 0 {
			_, more, err := parseURLFilters(braces[g[4]:g[5]], false, m)
			if err != nil {
				return SubQueryIn{}, err
			}
			filters = append(filters, more...)
		}
		q.Tags, q.Filters = tags, filters
	}
	return q, nil
}
