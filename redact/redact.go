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
// Masks already in the input are protected, so redacting twice gives the
// same result as redacting once. Adjacent masks count as one run. A match
// that lies wholly inside a run, such as "redacted" in "[redacted]" or
// "d][r" in "[redacted][redacted]", is not replaced, nor is one that starts
// or ends partway into a run, such as "d]x" in "[redacted]x": replacing it
// would cut a mask in two. A match that starts at a run's start and extends
// beyond it, such as "[redacted]hunter2", is replaced. A rule that matches
// arbitrary text in fixed-width chunks, such as `.{3}`, is idempotent only
// on text that holds no mask to begin with: the chunks after a mask shift.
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
	// Patterns are applied to text in order.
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
func (r *Redactor) String(s string) string {
	for i := range r.patterns {
		s = r.replace(&r.patterns[i], s)
	}
	return s
}

// Error returns the redacted message of err, or "" if err is nil. If the
// Error method panics, as it may for a typed nil pointer, Error returns
// [Mask].
func (r *Redactor) Error(err error) string {
	if err == nil {
		return ""
	}
	return r.String(text(err.Error))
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

// text returns the string made by f, which calls code outside this
// package, or [Mask] if f panics. fmt recovers panics in the methods it
// calls and prints them as "%!v(PANIC=...)"; such text is masked too, so
// the panic message is never passed on.
func text(f func() string) string {
	s := guard(f, Mask)
	if strings.Contains(s, "(PANIC=") {
		return Mask
	}
	return s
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

// replace applies one pattern rule to s.
func (r *Redactor) replace(p *PatternRule, s string) string {
	if p.Prefilter != nil && !p.Prefilter(s) {
		return s
	}
	matches := p.Regexp.FindAllStringSubmatchIndex(s, -1)
	if matches == nil {
		return s
	}
	masks := maskSpans(s)
	var b strings.Builder
	last := 0
	for _, m := range matches {
		start, end := m[0], m[1]
		for g := 2; g < len(m); g += 2 {
			if m[g] >= 0 {
				start, end = m[g], m[g+1]
				break
			}
		}
		if start < 0 || start == end {
			continue
		}
		text := s[start:end]
		if protected(masks, start, end) || (p.Check != nil && !p.Check(text)) {
			continue
		}
		b.WriteString(s[last:start])
		b.WriteString(r.mask(text))
		last = end
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// protected reports whether the range [start, end) of a match must be left
// as it is. masks are the sorted, disjoint mask runs of the text (see
// maskSpans). A range is protected if it lies wholly inside a run, or if it
// starts or ends inside one: replacing it would cut a mask in two, and the
// rule matched the text only together with part of a mask. A range that
// starts at a run's start and extends beyond the run, such as
// "[redacted]hunter2", is not protected.
func protected(masks [][2]int, start, end int) bool {
	if i := maskAt(masks, start); i >= 0 && (start > masks[i][0] || end <= masks[i][1]) {
		return true
	}
	i := maskAt(masks, end-1)
	return i >= 0 && end < masks[i][1]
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
