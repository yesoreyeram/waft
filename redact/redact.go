package redact

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"regexp/syntax"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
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
// A rule is given as the text of a regular expression and the options to
// compile it with, not as a compiled [regexp.Regexp]: [New] compiles it
// itself, into the regexp that finds matches and into a second one, made
// from the same parsed expression and options, that resumes a search
// after the start of the text with the text before it as context (see
// [Redactor.String]). A compiled Regexp does not record the syntax it was
// compiled with (Perl or POSIX, which differ in what ^, $ and . match), so
// the second regexp could not be made from it faithfully.
//
// If Pattern has capturing groups, only the text of the first group that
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
	// Pattern is the regular expression that finds candidate values, in
	// the syntax that Syntax selects. It must not be empty.
	Pattern string
	// Syntax selects the syntax of Pattern: [SyntaxPerl], the default, as
	// [regexp.Compile] reads it, or [SyntaxPOSIX], as
	// [regexp.CompilePOSIX] does (POSIX ERE, in which ^ and $ match at
	// line breaks too and . does not match a line break, with
	// leftmost-longest matching).
	Syntax Syntax
	// Longest selects leftmost-longest matching, as
	// [regexp.Regexp.Longest] does, instead of leftmost-first. Matching
	// with SyntaxPOSIX is always leftmost-longest.
	Longest bool
	// Check, if set, receives the text that would be replaced and reports
	// whether it really is sensitive. Use it to cut false positives, for
	// example with a checksum.
	Check func(text string) bool
	// Prefilter, if set, is called with the whole input before Pattern
	// runs. If it returns false the rule is skipped. It must return true for
	// every input Pattern could match; its purpose is to make the common case,
	// text with nothing to redact, cheap. A typical prefilter looks for a
	// literal the regexp requires.
	Prefilter func(s string) bool
}

// Syntax selects the syntax of a [PatternRule]'s Pattern.
type Syntax int

const (
	// SyntaxPerl is the syntax of [regexp.Compile], with leftmost-first
	// matching unless the rule sets Longest.
	SyntaxPerl Syntax = iota
	// SyntaxPOSIX is the syntax of [regexp.CompilePOSIX], with
	// leftmost-longest matching.
	SyntaxPOSIX
)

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
	// compiled and resume hold, for each pattern, the regexp that finds
	// its matches and the one that continues a search after the start of
	// the text (see [compileRule]).
	compiled []*regexp.Regexp
	resume   []*regexp.Regexp
	hashKey  []byte
	// maskPasswords is set if ClassSecret is enabled: URL then masks
	// every userinfo password.
	maskPasswords bool
}

// The reasons [New] gives for rejecting a pattern rule. Its error names the
// rule by its index and wraps one of these, for [errors.Is]; it never holds
// the rule's Pattern or Name, or the error of the regexp package, which
// quotes the pattern: a rule that matches a literal credential, logged
// when New fails, would leak it.
var (
	// ErrEmptyPattern: the Pattern is empty.
	ErrEmptyPattern = errors.New("empty pattern")
	// ErrInvalidPattern: the Pattern is not valid in its Syntax.
	ErrInvalidPattern = errors.New("invalid pattern syntax")
	// ErrUnknownSyntax: the Syntax is neither SyntaxPerl nor SyntaxPOSIX.
	ErrUnknownSyntax = errors.New("unknown Syntax")
	// ErrPatternGroups: the Pattern does not print back to an expression
	// with the same capturing groups (see the search in turn), which
	// regexp/syntax should not allow.
	ErrPatternGroups = errors.New("pattern group count mismatch")
)

// New builds a Redactor from rules. It returns an error if a key rule has an
// empty name, a pattern rule has an empty or invalid Pattern or an unknown
// Syntax, the hash key is empty or no class is given to [WithClasses]. The
// rules are copied, so later changes to them do not affect the Redactor.
//
// An error names a rule by its index in Rules.Keys or Rules.Patterns, with
// a reason from a fixed set (for a pattern rule, one of [ErrEmptyPattern],
// [ErrInvalidPattern], [ErrUnknownSyntax] and [ErrPatternGroups], which it
// wraps). It holds no text of the rules: no Pattern and no Name, which may
// hold the very secrets the rules are for.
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
		// Every rule is compiled, kept or not, so an invalid one is
		// found whatever the classes.
		re, resume, err := compileRule(p)
		if err != nil {
			return nil, fmt.Errorf("redact: pattern rule %d: %w", i, err)
		}
		if keep(p.Class) {
			r.patterns = append(r.patterns, p)
			r.compiled = append(r.compiled, re)
			r.resume = append(r.resume, resume)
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
// searches would read more than a fixed multiple of the length of s, the
// whole of s is replaced with one mask: no part of a result that is not a
// fixed point is passed on. The bytes a search reads are counted as it
// reads them, and it is stopped once the rule's allowance is spent: one
// search may read on far past the match it finds, so a pattern such as
// `a.*z|(b)` on "abab...", which reads to the end of the text for every
// match, fails closed instead of taking time quadratic in the length. Every decision depends only on s and
// the set of rules, not on their order, so the result does not either.
func (r *Redactor) String(s string) string {
	return r.text(s, false)
}

// text is [Redactor.String] of s, with the password of every URL in s
// masked too if urls is set (see [urlPasswordSpans]): the message of an
// error, written by user code.
func (r *Redactor) text(s string, urls bool) string {
	_, t, all := r.coverage(s, urls)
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
//
// If urls is set, the passwords of URLs (see [urlPasswordSpans]) are
// covered too. They are found in the same text as the matches, at every
// pass, and their ranges joined with those of the matches before any is
// masked: masking one first could hide from the other what it needs,
// such as the opening quote of `"password":"alice@example.com hunter2"`,
// taken for part of a password, without which the rule that matches the
// quoted value stops at the space.
func (r *Redactor) coverage(s string, urls bool) (covered [][2]int, t string, all bool) {
	t = s              // s with covered masked
	var segs []segment // the masks in t that replace ranges of s
	for pass := 0; ; pass++ {
		found, ok := r.matches(t)
		if !ok {
			return nil, "", true
		}
		if urls {
			found = append(found, urlPasswordSpans(t)...)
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
	covered, _, all := r.coverage(s, false)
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
// its searches (for the matches in turn, and again inside replaced values)
// would read more than a fixed multiple of len(t) (see [ruleSearch]).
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
		if p.Prefilter != nil && !prefilter(p.Prefilter, t) {
			continue
		}
		rs := ruleSearch{r: r, k: k, t: t, limit: limit}
		ok := rs.each(func(m []int) bool {
			add(p, m)
			// Search again from the start of the replaced text, for
			// matches of the same rule that begin inside it.
			for outer := m[1]; ; {
				start, _ := target(m)
				if start <= m[0] || start >= outer {
					return true
				}
				var ok bool
				if m, ok = rs.search(start, false); !ok {
					return false
				}
				if m == nil {
					return true
				}
				add(p, m)
			}
		})
		if !ok {
			return nil, false
		}
	}
	return spans, true
}

// ruleSearch runs the searches of one rule over the text t, charging each
// to the rule's allowance of limit bytes read.
//
// work counts the bytes the searches read, as they read them: a search
// reads the text through a reader that stops it once the allowance is
// spent, and then the whole text fails closed. One search may read far
// past the match it returns, even to the end of the text (`a.*z|(b)` on
// "abab..." does, for every match), so neither the number of matches nor
// their lengths bound the work; this does. It covers the matches found in
// turn, as FindAll would find them, and the searches again inside
// replaced values alike: FindAll itself is never called, since it finds
// every match before it returns, without a bound.
type ruleSearch struct {
	r     *Redactor
	k     int // the pattern
	t     string
	limit int
	work  int
}

// search returns the leftmost match of the pattern that starts at or after
// from, and false, the search cut short, if the allowance ran out. If
// resume is set, the text before from is context for ^, \b and \B, as for
// FindAll after a match ending at from (see [Redactor.findFrom]);
// otherwise from counts as the start of the text.
func (rs *ruleSearch) search(from int, resume bool) ([]int, bool) {
	re := rs.r.compiled[rs.k]
	if n := len(rs.t) - from; n <= shortSearch {
		// Short enough to charge whole before it runs, and search
		// faster than through a reader.
		meter(n + 1)
		if rs.work += n + 1; rs.work > rs.limit {
			return nil, false
		}
		if resume {
			return rs.r.findFromString(rs.k, rs.t, from), true
		}
		return shift(re.FindStringSubmatchIndex(rs.t[from:]), from), true
	}
	in := &meteredReader{s: rs.t, i: from, left: rs.limit - rs.work}
	var m []int
	if resume {
		m = rs.r.findFrom(rs.k, in, from)
	} else {
		m = shift(re.FindReaderSubmatchIndex(in), from)
	}
	rs.work += in.read + 1
	meter(in.read + 1)
	return m, !in.cut
}

// each calls yield with the matches of the pattern in turn, as
// [regexp.Regexp.FindAllStringSubmatchIndex] gives them: after each, the
// next search starts at its end, an empty match right after a match is
// skipped, and an empty match moves the start on by one rune. It stops if
// yield returns false, and reports false if the allowance ran out or
// yield returned false.
func (rs *ruleSearch) each(yield func(m []int) bool) bool {
	prevEnd := -1
	for pos := 0; pos <= len(rs.t); {
		m, ok := rs.search(pos, true)
		if !ok {
			return false
		}
		if m == nil {
			return true
		}
		accept := true
		if m[1] == pos {
			accept = m[0] != prevEnd
			if _, w := utf8.DecodeRuneInString(rs.t[pos:]); w > 0 {
				pos += w
			} else {
				pos = len(rs.t) + 1
			}
		} else {
			pos = m[1]
		}
		prevEnd = m[1]
		if accept && !yield(m) {
			return false
		}
	}
	return true
}

// shift adds off to every position in the match m, leaving out the groups
// that took no part (-1). It returns nil for nil.
func shift(m []int, off int) []int {
	for g := range m {
		if m[g] >= 0 {
			m[g] += off
		}
	}
	return m
}

// findFrom returns the leftmost match of pattern k in t that starts at or
// after pos, as [regexp.Regexp.FindAllStringSubmatchIndex] finds it after
// a match ending at pos: the text before pos is context for ^, \b and \B,
// though no match may start there. It reads t from the rune before pos,
// with the resume regexp of the pattern, whose groups are those of the
// pattern shifted by one.
func (r *Redactor) findFrom(k int, in *meteredReader, pos int) []int {
	if pos == 0 {
		return r.compiled[k].FindReaderSubmatchIndex(in)
	}
	_, w := utf8.DecodeLastRuneInString(in.s[:pos])
	in.i -= w
	m := r.resume[k].FindReaderSubmatchIndex(in)
	if m == nil {
		return nil
	}
	return shift(m[2:], pos-w)
}

// shortSearch is the length of text up to which a search is charged the
// whole text left, before it runs, rather than the bytes it reads.
const shortSearch = 256

// findFromString is findFrom for a string, without a reader.
func (r *Redactor) findFromString(k int, t string, pos int) []int {
	if pos == 0 {
		return r.compiled[k].FindStringSubmatchIndex(t)
	}
	_, w := utf8.DecodeLastRuneInString(t[:pos])
	m := r.resume[k].FindStringSubmatchIndex(t[pos-w:])
	if m == nil {
		return nil
	}
	return shift(m[2:], pos-w)
}

// meteredReader reads the runes of s from i, as a regexp reads a string
// (an invalid byte is U+FFFD, one byte wide), counting the bytes read. It
// ends the text once left bytes have been read, and records that it cut
// it: the search result is then not to be trusted.
type meteredReader struct {
	s    string
	i    int
	left int  // bytes it may still read
	read int  // bytes read
	cut  bool // it ended the text early
}

func (r *meteredReader) ReadRune() (rune, int, error) {
	if r.i >= len(r.s) {
		return 0, 0, io.EOF
	}
	if r.left <= 0 {
		r.cut = true
		return 0, 0, io.EOF
	}
	c, w := rune(r.s[r.i]), 1
	if c >= utf8.RuneSelf {
		c, w = utf8.DecodeRuneInString(r.s[r.i:])
	}
	r.i += w
	r.left -= w
	r.read += w
	return c, w, nil
}

// compileRule compiles the Pattern of p, with the options p gives, into
// the regexp that finds its matches and the regexp that resumes a search
// after the start of the text: "(?s:.)(pattern)", in the same matching
// mode. Run on the text from the rune before a position, the group 1 of
// the second is the leftmost match of the first that starts at or after
// that position, with the rune before it as context, as the first would
// see it in the whole text. Go's regexp package cannot start a search at
// an offset with the text before it as context, and FindAll, which can,
// reads on to the end of the text for each match without a bound on the
// number of matches.
//
// Both come from the same source: the pattern, parsed with the flags that
// regexp.Compile or regexp.CompilePOSIX use, and the rule's matching mode.
// The second is made from the parsed expression, printed again (in Perl
// syntax, every flag explicit, so ^ in POSIX syntax prints as (?m:^)): a
// POSIX pattern cannot be wrapped as text, and text such as an
// unterminated \Q would swallow the closing parenthesis.
//
// The error is one of the reasons of [New], never the error of the regexp
// package, which quotes the pattern.
func compileRule(p PatternRule) (re, resume *regexp.Regexp, err error) {
	if p.Pattern == "" {
		return nil, nil, ErrEmptyPattern
	}
	var flags syntax.Flags
	switch p.Syntax {
	case SyntaxPerl:
		flags = syntax.Perl
		re, err = regexp.Compile(p.Pattern)
	case SyntaxPOSIX:
		flags = syntax.POSIX
		re, err = regexp.CompilePOSIX(p.Pattern)
	default:
		return nil, nil, ErrUnknownSyntax
	}
	if err != nil {
		return nil, nil, ErrInvalidPattern
	}
	tree, err := syntax.Parse(p.Pattern, flags)
	if err != nil {
		return nil, nil, ErrInvalidPattern
	}
	resume, err = regexp.Compile("(?s:.)(" + tree.String() + ")")
	if err != nil || resume.NumSubexp() != re.NumSubexp()+1 {
		return nil, nil, ErrPatternGroups
	}
	if p.Longest || p.Syntax == SyntaxPOSIX {
		re.Longest() // CompilePOSIX has set it already
		resume.Longest()
	}
	return re, resume, nil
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
// Besides what the rules match, the password of every URL in the message
// is masked, whatever the rules, in any form: "scheme://user:pass@host",
// "//user:pass@host" or "scheme:user:pass@host" (see [urlPasswordSpans]).
// An Error method is user code that may write a URL itself, such as that
// of a *url.Error it wraps. The passwords and the matches are found in the
// same original text and masked in one rewrite, so neither can hide the
// other's secret.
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
	red, ok := r.redactMessage(s, &b)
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
	return r.redact(s, false, b)
}

// redactMessage is [Redactor.redactText] for the message of an error: the
// password of every URL in it is masked too, whatever the rules, in the
// same rewrite (see [Redactor.coverage]). The message is user code's
// text, and may hold the URL of a *url.Error that it wraps. All of it is
// looked at, not only the parts that Error methods wrote, since redacting
// the result again reads it as the message of one error.
func (r *Redactor) redactMessage(s string, b *budget) (string, bool) {
	return r.redact(s, true, b)
}

// redact is redactText, or redactMessage if urls is set.
func (r *Redactor) redact(s string, urls bool, b *budget) (string, bool) {
	if !b.takeN(textCost(len(s))) {
		return "", false
	}
	red := r.text(s, urls)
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
	meter(len(s))
	return strings.Contains(s, "(PANIC=")
}

// prefilter calls f, a rule's Prefilter, on t: work that reads t, as
// far as the meter knows (see [workMeter]).
func prefilter(f func(string) bool, t string) bool {
	meter(len(t))
	return f(t)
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
