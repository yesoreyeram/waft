package redact

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Mask replaces redacted text when no hash key is configured.
const Mask = "[redacted]"

// maskPrefix starts every replacement, hashed or not.
const maskPrefix = "[redacted"

// isMask reports whether s is a complete replacement: [Mask] or a hashed
// mask "[redacted:" followed by 8 lower-case hex digits and "]".
func isMask(s string) bool {
	if s == Mask {
		return true
	}
	if len(s) != len(maskPrefix)+10 || !strings.HasPrefix(s, maskPrefix+":") || s[len(s)-1] != ']' {
		return false
	}
	for _, c := range []byte(s[len(maskPrefix)+1 : len(s)-1]) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// maskSpans returns the [start, end) ranges of the complete masks in s.
// Adjacent masks form one range, so text made only of masks, such as
// "d][r" in "[redacted][redacted]", counts as lying inside a mask.
func maskSpans(s string) [][2]int {
	var spans [][2]int
	for i := 0; ; {
		j := strings.Index(s[i:], maskPrefix)
		if j < 0 {
			return spans
		}
		start := i + j
		for _, n := range []int{len(Mask), len(maskPrefix) + 10} {
			if start+n <= len(s) && isMask(s[start:start+n]) {
				if k := len(spans) - 1; k >= 0 && spans[k][1] == start {
					spans[k][1] = start + n
				} else {
					spans = append(spans, [2]int{start, start + n})
				}
				break
			}
		}
		i = start + len(maskPrefix)
	}
}

// Class is a classification tag carried by every rule.
type Class string

// Classes used by [DefaultRules].
const (
	// ClassSecret marks credentials: passwords, tokens, keys, cookies.
	ClassSecret Class = "secret"
	// ClassPII marks personal data: email addresses, card numbers.
	ClassPII Class = "pii"
)

// KeyRule marks a key name as sensitive. The value stored under a matching
// key is replaced as a whole.
//
// Matching ignores case and the separators '-', '_', '.' and ' ', and a key
// matches when it equals Name or ends with it. The rule "token" therefore
// matches "Token", "access_token" and "X-Auth-Token", but not "max_tokens".
type KeyRule struct {
	// Name is the key name to match. It must not be empty.
	Name string
	// Class classifies the rule.
	Class Class
}

// PatternRule finds sensitive values inside free text.
//
// If Regexp has capturing groups, only the text of the first group that
// took part in the match is replaced, which keeps context such as "Bearer "
// or "password=". Otherwise the whole match is replaced.
//
// Every rule runs on the original input; see [Redactor.String] for how
// matches are combined.
//
// Masks already in the input are protected, and redacting twice gives the
// same result as redacting once, whatever the rules. Adjacent masks count
// as one run. A match that lies wholly inside a run, such as "redacted" in
// "[redacted]" or "d][r" in "[redacted][redacted]", is ignored. A match
// that overlaps part of a run, such as "[redacted]hunter2" or "d]x" in
// "[redacted]x", is widened to the whole run, so a mask is never cut in
// two.
type PatternRule struct {
	// Name identifies the rule, for example "jwt".
	Name string
	// Class classifies the rule.
	Class Class
	// Regexp finds candidate values. It must not be nil.
	Regexp *regexp.Regexp
	// Check, if set, receives the text that would be replaced and reports
	// whether it really is sensitive. Use it to cut false positives, for
	// example with a checksum.
	Check func(text string) bool
	// Prefilter, if set, is called with the whole input before Regexp runs.
	// If it returns false the rule is skipped. It must return true for every
	// input Regexp could match; its purpose is to make the common case,
	// text with nothing to redact, cheap. A typical prefilter looks for a
	// literal the regexp requires.
	Prefilter func(s string) bool
}

// Rules is the set of rules a [Redactor] applies. Start from [DefaultRules]
// and append your own, or build a set from scratch.
type Rules struct {
	// Keys are the sensitive key names.
	Keys []KeyRule
	// Patterns find sensitive values in text. Each runs on the original
	// text, so their order does not matter.
	Patterns []PatternRule
}

// Option configures a [Redactor].
type Option func(*options)

type options struct {
	hashKey    []byte
	hashSet    bool
	classes    []Class
	classesSet bool
}

// WithHashKey replaces redacted text with "[redacted:" followed by the first
// 8 hex digits of HMAC-SHA256(key, text) and "]". Equal values produce equal
// output, so they can be correlated without being exposed. Keep the key
// secret: anyone who has it can test guesses against the output. The key
// must not be empty; it is copied.
func WithHashKey(key []byte) Option {
	return func(o *options) {
		o.hashKey = slices.Clone(key)
		o.hashSet = true
	}
}

// WithClasses keeps only the rules whose Class is one of classes. Without
// this option every rule applies.
func WithClasses(classes ...Class) Option {
	return func(o *options) {
		o.classes = slices.Clone(classes)
		o.classesSet = true
	}
}

// Redactor applies a fixed set of rules. Build it with [New]. It is
// immutable and safe for concurrent use.
type Redactor struct {
	keys     []string // normalised key names
	patterns []PatternRule
	hashKey  []byte
	// maskPasswords is set if ClassSecret is enabled: URL then masks
	// every userinfo password.
	maskPasswords bool
}

// New builds a Redactor from rules. It returns an error if a key rule has an
// empty name, a pattern rule has no Regexp, the hash key is empty or no
// class is given to [WithClasses]. The rules are copied, so later changes to
// them do not affect the Redactor. That includes each Regexp: the Redactor
// keeps its own copy, made with the matching mode (see
// [regexp.Regexp.Longest]) the original has when New is called.
func New(rules Rules, opts ...Option) (*Redactor, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	if o.hashSet && len(o.hashKey) == 0 {
		return nil, errors.New("redact: hash key is empty")
	}
	if o.classesSet && len(o.classes) == 0 {
		return nil, errors.New("redact: WithClasses needs at least one class")
	}
	keep := func(c Class) bool { return !o.classesSet || slices.Contains(o.classes, c) }

	r := &Redactor{hashKey: o.hashKey, maskPasswords: keep(ClassSecret)}
	for i, k := range rules.Keys {
		name := string(normalize(nil, k.Name))
		if name == "" {
			return nil, fmt.Errorf("redact: key rule %d has an empty name", i)
		}
		if keep(k.Class) {
			r.keys = append(r.keys, name)
		}
	}
	for i, p := range rules.Patterns {
		if p.Regexp == nil {
			return nil, fmt.Errorf("redact: pattern rule %d (%q) has no regexp", i, p.Name)
		}
		if keep(p.Class) {
			// A shallow copy, as the deprecated Regexp.Copy made: it
			// keeps the matching mode, and a later Longest call on the
			// caller's Regexp does not reach it.
			re := *p.Regexp
			p.Regexp = &re
			r.patterns = append(r.patterns, p)
		}
	}
	return r, nil
}

// String returns s with every pattern match replaced.
//
// Every rule finds its matches in s itself, not in text that another rule
// has already changed, so the order of the rules does not matter and one
// rule's replacement never hides a match of another. A rule with a
// capturing group is also searched again from the start of each text it
// replaces, so a value that holds another match of the same rule, as in
// "password= token='a b'", is found too; for that search the start of the
// replaced text counts as the start of the text for ^, \A and \b.
// Overlapping and adjacent matches are merged, and each merged range of s
// is replaced with one mask. With [WithHashKey], the hash is over the
// original text of the merged range.
//
// Replacing text can change what the rules see: a mask in place of a line
// break, for example, lets a quoted value run on. So the rules run again on
// the result, and every new match is mapped back to s and merged, until
// nothing changes. The result is therefore idempotent: redacting it again
// changes nothing. If that takes more than a few passes, or one rule's
// repeated searches would cost more than a fixed multiple of the length of
// s, the whole of s is replaced with one mask: no part of a result that
// is not a fixed point is passed on. Every decision depends only on s and
// the set of rules, not on their order, so the result does not either.
func (r *Redactor) String(s string) string {
	_, t, all := r.coverage(s)
	if all {
		return r.mask(s)
	}
	return t
}

// coverage returns the ranges of s that [Redactor.String] masks, as byte
// ranges of s itself (merged, sorted and disjoint), and s with them
// masked. It reports all if String masks s as a whole instead. Code that
// needs to know which part of s a match covered reads these ranges, never
// the rendered text: a mask in the result can look like the input.
func (r *Redactor) coverage(s string) (covered [][2]int, t string, all bool) {
	t = s              // s with covered masked
	var segs []segment // the masks in t that replace ranges of s
	for pass := 0; ; pass++ {
		found, ok := r.matches(t)
		if !ok {
			return nil, "", true
		}
		grew := false
		for _, m := range found {
			start, end := toOriginal(segs, m[0], m[1])
			if !contains(covered, start, end) {
				covered = append(covered, [2]int{start, end})
				grew = true
			}
		}
		if !grew {
			return covered, t, false
		}
		if pass == maxPasses-1 {
			return nil, "", true
		}
		covered = merge(covered)
		t, segs = r.render(s, covered)
	}
}

// matched reports whether [Redactor.String] masks any part of s, from the
// ranges it masks rather than by comparing its result with s.
func (r *Redactor) matched(s string) bool {
	covered, _, all := r.coverage(s)
	return all || len(covered) > 0
}

// maxPasses bounds the passes of [Redactor.String]. One pass finds the
// matches and one more confirms that the result is stable; more are needed
// only when a mask changes what a rule sees.
const maxPasses = 8

// segment records that the text t[t0:t1] is the mask for s[s0:s1].
type segment struct{ t0, t1, s0, s1 int }

// render returns s with each range in covered, which must be sorted,
// disjoint and not adjacent, replaced with its mask, and the segments that
// map those masks back to s.
func (r *Redactor) render(s string, covered [][2]int) (string, []segment) {
	var b strings.Builder
	segs := make([]segment, 0, len(covered))
	last := 0
	for _, c := range covered {
		b.WriteString(s[last:c[0]])
		t0 := b.Len()
		b.WriteString(r.mask(s[c[0]:c[1]]))
		segs = append(segs, segment{t0, b.Len(), c[0], c[1]})
		last = c[1]
	}
	b.WriteString(s[last:])
	return b.String(), segs
}

// toOriginal maps the range [start, end) of the rendered text back to s: a
// position inside a mask maps to the whole range the mask replaced.
func toOriginal(segs []segment, start, end int) (int, int) {
	// The last segment starting at or before start, and before end.
	if i := sort.Search(len(segs), func(i int) bool { return segs[i].t0 > start }) - 1; i >= 0 {
		if g := segs[i]; start < g.t1 {
			start = g.s0
		} else {
			start -= g.t1 - g.s1
		}
	}
	if i := sort.Search(len(segs), func(i int) bool { return segs[i].t0 >= end }) - 1; i >= 0 {
		if g := segs[i]; end <= g.t1 {
			end = g.s1
		} else {
			end -= g.t1 - g.s1
		}
	}
	return start, end
}

// contains reports whether [start, end) lies inside one of the merged
// ranges in covered.
func contains(covered [][2]int, start, end int) bool {
	i := sort.Search(len(covered), func(i int) bool { return covered[i][0] > start }) - 1
	return i >= 0 && end <= covered[i][1]
}

// merge sorts ranges and joins those that overlap or touch.
func merge(ranges [][2]int) [][2]int {
	slices.SortFunc(ranges, func(a, b [2]int) int { return a[0] - b[0] })
	out := ranges[:0]
	for _, c := range ranges {
		if k := len(out) - 1; k >= 0 && c[0] <= out[k][1] {
			out[k][1] = max(out[k][1], c[1])
			continue
		}
		out = append(out, c)
	}
	return out
}

// matches returns the [start, end) ranges of t that the pattern rules
// replace, in no particular order. A match that is empty, fails its rule's
// Check or lies wholly inside a run of masks already in t (see maskSpans)
// is left out; a match that overlaps part of a run is widened to the whole
// run, so a mask is never cut in two. It reports false if, for some rule,
// searching again inside replaced values would cost more than a fixed
// multiple of len(t).
//
// That limit is per rule: each rule's searches are counted on their own,
// so whether it is reached does not depend on the order of the rules (a
// count shared by all rules, checked before each search, was reached by
// one order and not by another). The work of one call is bounded by the
// number of rules times the limit.
func (r *Redactor) matches(t string) ([][2]int, bool) {
	var spans, masks [][2]int
	masksFound := false
	add := func(p *PatternRule, m []int) {
		start, end := target(m)
		if start == end {
			return
		}
		if !masksFound {
			masks, masksFound = maskSpans(t), true
		}
		i, j := maskAt(masks, start), maskAt(masks, end-1)
		if i >= 0 && i == j {
			return // wholly inside a run of masks
		}
		if p.Check != nil && !p.Check(t[start:end]) {
			return
		}
		if i >= 0 {
			start = masks[i][0]
		}
		if j >= 0 {
			end = masks[j][1]
		}
		spans = append(spans, [2]int{start, end})
	}
	limit := 8*len(t) + 4096
	for k := range r.patterns {
		p := &r.patterns[k]
		work := 0 // this rule's searches inside replaced values
		if p.Prefilter != nil && !p.Prefilter(t) {
			continue
		}
		for _, m := range p.Regexp.FindAllStringSubmatchIndex(t, -1) {
			add(p, m)
			// Search again from the start of the replaced text, for
			// matches of the same rule that begin inside it.
			for outer := m[1]; ; {
				pos, _ := target(m)
				if pos <= m[0] || pos >= outer {
					break
				}
				if work > limit {
					return nil, false
				}
				m = p.Regexp.FindStringSubmatchIndex(t[pos:])
				if m == nil {
					work += len(t) - pos
					break
				}
				for g := range m {
					if m[g] >= 0 {
						m[g] += pos
					}
				}
				work += m[1] - pos
				add(p, m)
			}
		}
	}
	return spans, true
}

// target returns the range a match replaces: the first capturing group
// that took part in the match, or else the whole match.
func target(m []int) (int, int) {
	for g := 2; g < len(m); g += 2 {
		if m[g] >= 0 {
			return m[g], m[g+1]
		}
	}
	return m[0], m[1]
}

// Error returns the redacted message of err, or "" if err is nil. The
// message is written by the same bounded formatter as logged values: an
// error made by errors.Join, whose Error method calls Error on every error
// it holds, costs one visit per error. If any part of the message could
// not be written in full (a part past the traversal budget or the text
// limit, a cycle, or an Error method that panics, as one may for a typed
// nil pointer), the result is [Mask]: the parts that were written could
// hold the start of a secret whose end was cut, which the rules would not
// match.
//
// The result is a fixed point: as the message of an error, it gives
// itself again. So it is [Mask] too if redacting the message would take
// it past the text limit of the formatter (masks can be longer than what
// they replace) or past the budget, which charges the message as
// [Redactor.Attr] charges a string, or if it holds text that the
// formatter takes for a recovered panic, "(PANIC=".
func (r *Redactor) Error(err error) string {
	if err == nil {
		return ""
	}
	b := budget{left: maxVisits}
	s, cut := formatAny(err, &b, 0)
	if cut {
		return Mask
	}
	red, ok := r.redactText(s, &b)
	if !ok || len(red) > maxFormatLen || panicked(red) {
		return Mask
	}
	return red
}

// redactText returns [Redactor.String] of s, having charged budget b for
// reading s, one visit per KiB, before, and for the result, if it is
// longer, after: masks can be longer than the text they replace, and
// whatever reads the result again (the next handler, or a second
// redaction) reads all of it. It reports false, the budget spent, if b
// does not have either charge. So redacting the result again never costs
// more than redacting s did.
func (r *Redactor) redactText(s string, b *budget) (string, bool) {
	if !b.takeN(textCost(len(s))) {
		return "", false
	}
	red := r.String(s)
	if !b.takeN(max(textCost(len(red))-textCost(len(s)), 0)) {
		return "", false
	}
	return red, true
}

// guard returns f(), or fallback if f panics. Every call into code outside
// this package (Error, String, Format and LogValue methods, and fmt, which
// calls them) goes through it, so a panicking method or a typed nil
// receiver cannot crash the caller or pass on the panic message.
func guard[T any](f func() T, fallback T) (out T) {
	defer func() {
		if recover() != nil {
			out = fallback
		}
	}()
	return f()
}

// panicked reports whether s, the result of a method outside this
// package, holds a panic that fmt recovered: fmt recovers panics in the
// methods it calls and writes them as "%!v(PANIC=...)". Such text is
// masked, so the panic message is never passed on. Callers check s
// against the budget and the text limit first: this reads all of it.
func panicked(s string) bool {
	return strings.Contains(s, "(PANIC=")
}

// SensitiveKey reports whether key matches one of the key rules.
func (r *Redactor) SensitiveKey(key string) bool {
	var buf [64]byte
	n := normalize(buf[:0], key)
	for _, k := range r.keys {
		if len(n) >= len(k) && string(n[len(n)-len(k):]) == k {
			return true
		}
	}
	return false
}

// maskAt returns the index of the run in masks that holds position pos, or
// -1. The only candidate is the last run starting at or before pos, found by
// binary search.
func maskAt(masks [][2]int, pos int) int {
	i := sort.Search(len(masks), func(i int) bool { return masks[i][0] > pos }) - 1
	if i >= 0 && pos < masks[i][1] {
		return i
	}
	return -1
}

// mask returns the replacement for a sensitive value. A value that already
// is a mask is returned as it is, so a hashed mask is never hashed again.
func (r *Redactor) mask(value string) string {
	if isMask(value) {
		return value
	}
	if r.hashKey == nil {
		return Mask
	}
	h := hmac.New(sha256.New, r.hashKey)
	h.Write([]byte(value))
	sum := h.Sum(nil)
	return maskPrefix + ":" + hex.EncodeToString(sum[:4]) + "]"
}

// normalize appends key to dst in ASCII lower case, without the separators
// '-', '_', '.' and ' '.
func normalize(dst []byte, key string) []byte {
	for i := 0; i < len(key); i++ {
		c := key[i]
		switch {
		case c == '-' || c == '_' || c == '.' || c == ' ':
			continue
		case 'A' <= c && c <= 'Z':
			c += 'a' - 'A'
		}
		dst = append(dst, c)
	}
	return dst
}
