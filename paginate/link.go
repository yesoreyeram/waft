package paginate

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/yesoreyeram/waft/faults"
)

// Limits of the Link header parser. A header past them is malformed.
const (
	maxLinkHeader = 8 << 10 // bytes in one Link header value
	maxLinks      = 64      // links in one Link header value
)

// Link pages by following the rel="next" link of the Link header (RFC 8288).
// The first request is the start URL. Each next link is resolved against the
// URL of the request that returned it.
//
// A next link must have the scheme and host of the start URL, so credentials
// the fetch function sends are never sent to another origin. A link on
// another origin is a [CodeCrossOriginLink] error. Build a Link with
// [NewLink].
type Link struct {
	start *url.URL
}

// NewLink returns a Link strategy that starts at start, an absolute URL. The
// error for an invalid start URL does not include it, since it may carry
// credentials.
func NewLink(start string) (*Link, error) {
	u, err := url.Parse(start)
	if err != nil || !u.IsAbs() || u.Host == "" {
		return nil, invalidConfig("start URL is not an absolute URL")
	}
	return &Link{start: u}, nil
}

// First returns the request for the start URL.
func (l *Link) First() Request {
	if l == nil || l.start == nil {
		return Request{}
	}
	return Request{URL: l.start.String()}
}

// Next follows the rel="next" link in res.Header, or reports no next page
// when there is none. A header that does not parse is a [CodeBadLink] error.
func (l *Link) Next(prev Request, res Response) (Request, bool, error) {
	if l == nil || l.start == nil {
		return Request{}, false, invalidConfig("use NewLink to create a Link strategy")
	}
	target, ok, err := nextLink(res.Header.Values("Link"))
	if err != nil || !ok {
		return Request{}, false, err
	}
	base, err := url.Parse(prev.URL)
	if err != nil {
		return Request{}, false, badLink("the URL of the previous request is not valid")
	}
	ref, err := url.Parse(target)
	if err != nil {
		return Request{}, false, badLink("the next link is not a valid URL")
	}
	next := base.ResolveReference(ref)
	if !sameOrigin(next, l.start) {
		return Request{}, false, faults.New(faults.Policy, CodeCrossOriginLink,
			"The next page is on another server, so it was not followed.")
	}
	return Request{URL: next.String()}, true, nil
}

// sameOrigin reports whether a and b have the same scheme, host and port. The
// host is compared with ASCII-only case folding, because Unicode folding can
// equate names that the HTTP transport resolves differently. Default ports
// count as the port they stand for.
func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && asciiEqualFold(a.Hostname(), b.Hostname()) && effectivePort(a) == effectivePort(b)
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch u.Scheme {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}

func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// link is one <target> with the parameters that matter here.
type link struct {
	target string
	next   bool // the rel parameter includes "next"
}

// nextLink returns the target of the first rel="next" link across the Link
// header values. Every value is parsed before a target is returned, so a
// malformed value is always an error.
func nextLink(values []string) (string, bool, error) {
	found := ""
	for _, v := range values {
		links, err := parseLink(v)
		if err != nil {
			return "", false, err
		}
		for _, l := range links {
			if l.next && found == "" {
				found = l.target
			}
		}
	}
	return found, found != "", nil
}

// parseLink parses one Link header value: a comma-separated list of
// <target> followed by ;-separated parameters. Only the rel parameter is
// read. Its name is case-insensitive, and its value is a list of relation
// types, so rel="next last" counts as next.
func parseLink(s string) ([]link, error) {
	if len(s) > maxLinkHeader {
		return nil, badLink(fmt.Sprintf("Link header longer than %d bytes", maxLinkHeader))
	}
	var links []link
	i := 0
	for {
		i = skipBlanks(s, i)
		if i == len(s) {
			return links, nil
		}
		if s[i] == ',' {
			i++
			continue
		}
		if s[i] != '<' {
			return nil, badLink(fmt.Sprintf("expected '<' at byte %d", i))
		}
		end := strings.IndexByte(s[i:], '>')
		if end < 0 {
			return nil, badLink(fmt.Sprintf("unterminated link target at byte %d", i))
		}
		if end == 1 {
			return nil, badLink(fmt.Sprintf("empty link target at byte %d", i))
		}
		l := link{target: s[i+1 : i+end]}
		i += end + 1
		next, after, err := parseParams(s, i)
		if err != nil {
			return nil, err
		}
		l.next = next
		i = after
		links = append(links, l)
		if len(links) > maxLinks {
			return nil, badLink(fmt.Sprintf("more than %d links in one header", maxLinks))
		}
	}
}

// parseParams reads the ;-separated parameters after a link target, starting
// at i. It stops before the next ',' or at the end, and reports whether the
// rel parameter includes "next".
func parseParams(s string, i int) (bool, int, error) {
	next := false
	relSeen := false
	anchored := false
	for {
		i = skipBlanks(s, i)
		if i == len(s) || s[i] == ',' {
			return next && !anchored, i, nil
		}
		if s[i] != ';' {
			return false, i, badLink(fmt.Sprintf("expected ';' or ',' at byte %d", i))
		}
		i = skipBlanks(s, i+1)
		start := i
		for i < len(s) && isTokenChar(s[i]) {
			i++
		}
		name := s[start:i]
		if name == "" {
			return false, i, badLink(fmt.Sprintf("empty parameter name at byte %d", start))
		}
		i = skipBlanks(s, i)
		var value string
		if i < len(s) && s[i] == '=' {
			i = skipBlanks(s, i+1)
			var err error
			if i < len(s) && s[i] == '"' {
				value, i, err = unquote(s, i)
				if err != nil {
					return false, i, err
				}
			} else {
				start = i
				for i < len(s) && s[i] != ';' && s[i] != ',' && !isBlank(s[i]) {
					i++
				}
				value = s[start:i]
			}
		}
		// RFC 8288: only the first rel parameter counts; later ones are ignored.
		// An anchor parameter changes the context, so the link is not usable
		// as the current page's next link and the whole link is excluded.
		switch {
		case strings.EqualFold(name, "rel") && !relSeen:
			relSeen = true
			for _, rel := range strings.Fields(value) {
				if strings.EqualFold(rel, "next") {
					next = true
				}
			}
		case strings.EqualFold(name, "anchor"):
			anchored = true
		}
	}
}

// unquote reads the quoted string that starts at s[i] and returns its value
// and the index after the closing quote. A backslash escapes the next byte.
func unquote(s string, i int) (string, int, error) {
	var b strings.Builder
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '"':
			return b.String(), j + 1, nil
		case '\\':
			if j+1 < len(s) {
				j++
				b.WriteByte(s[j])
			}
		default:
			b.WriteByte(s[j])
		}
	}
	return "", i, badLink(fmt.Sprintf("unterminated quoted string at byte %d", i))
}

func skipBlanks(s string, i int) int {
	for i < len(s) && isBlank(s[i]) {
		i++
	}
	return i
}

func isBlank(c byte) bool { return c == ' ' || c == '\t' }

// isTokenChar reports whether c may appear in a parameter name (an RFC 7230
// token character).
func isTokenChar(c byte) bool {
	return c > ' ' && c < 0x7f && !strings.ContainsRune(`()<>@,;:\"/[]?={}`, rune(c))
}
