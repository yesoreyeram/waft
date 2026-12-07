package redact

import (
	"log/slog"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// TestSearchReadsBounded checks that the searches of one rule are charged
// the bytes they read, not the matches they find: with `a.*z|(b)` on
// repeated "ab", every search tries "a.*z" to the end of the text before it
// settles on the next "b", so finding every match, as FindAll does, reads
// the text once per match. The allowance runs out early instead, and the
// text fails closed.
func TestSearchReadsBounded(t *testing.T) {
	r, err := New(Rules{Patterns: []PatternRule{{Name: "az", Pattern: `a.*z|(b)`}}})
	if err != nil {
		t.Fatal(err)
	}
	in := strings.Repeat("ab", 32<<10) // 64 KiB
	runBounded(t, func() {
		if got := r.String(in); got != Mask {
			t.Errorf("String = %.40q, want the mask", got)
		}
		if got := r.Attr(slog.String("k", in)); got.Value.String() != Mask {
			t.Errorf("Attr = %.40q, want the mask", got.Value.String())
		}
	})
	// Searches that stop at the end of a line read each line once: many
	// matches, each found, within the allowance.
	if got := r.String(strings.Repeat("ab\n", 10_000)); got != strings.Repeat("a[redacted]\n", 10_000) {
		t.Errorf("String of matches that stop early = %.40q", got)
	}
}

// TestRuleSearchAllowance checks the allowance of TestSearchReadsBounded
// directly: the searches stop once it is spent, having read no more, and
// long before every match is found.
func TestRuleSearchAllowance(t *testing.T) {
	r, err := New(Rules{Patterns: []PatternRule{{Name: "az", Pattern: `a.*z|(b)`}}})
	if err != nil {
		t.Fatal(err)
	}
	in := strings.Repeat("ab", 32<<10)
	limit := 8*len(in) + 4096
	rs := ruleSearch{r: r, k: 0, t: in, limit: limit}
	found := 0
	if rs.each(func([]int) bool { found++; return true }) {
		t.Fatalf("all %d matches found within the allowance", found)
	}
	if rs.work > limit+1 {
		t.Errorf("searches read %d bytes, past the allowance of %d", rs.work, limit)
	}
	if found > limit/len(in)+1 {
		t.Errorf("found %d matches, more than the allowance reads the text whole", found)
	}
}

// TestPOSIXRuleEveryLine checks that a POSIX rule keeps POSIX semantics in
// every search, not only the first: in POSIX syntax ^ matches after every
// line break, so a rule for "^token=" masks the token on each line. The
// search that resumes after a match once read the pattern again in Perl
// syntax, where ^ matches only at the start of the text, and missed every
// later line: the passes that run the rules again on the result found
// the second, and the tokens from the third line on were left visible.
func TestPOSIXRuleEveryLine(t *testing.T) {
	r, err := New(Rules{Patterns: []PatternRule{{Name: "token", Pattern: `^token=(.*)`, Syntax: SyntaxPOSIX}}})
	if err != nil {
		t.Fatal(err)
	}
	in := "token=first\ntoken=hunter2"
	if got, want := r.String(in), "token=[redacted]\ntoken=[redacted]"; got != want {
		t.Errorf("String(%q) = %q, want %q", in, got, want)
	}
	lines := strings.Repeat("token=abc\n", 12)
	if got, want := r.String(lines), strings.Repeat("token=[redacted]\n", 12); got != want {
		t.Errorf("12 lines = %q, want every token masked", got)
	}
	// Past the length up to which searches run on the string directly.
	long := strings.Repeat("x", 300) + "\n" + in + "\n" + strings.Repeat("y", 300)
	if got := r.String(long); strings.Contains(got, "hunter2") || strings.Contains(got, "first") {
		t.Errorf("long text: token kept in %q", got)
	}
}

// modes are the ways a rule's pattern can be compiled.
var modes = []struct {
	syntax  Syntax
	longest bool
}{
	{SyntaxPerl, false},
	{SyntaxPerl, true},
	{SyntaxPOSIX, false},
	{SyntaxPOSIX, true},
}

// reference compiles src as the regexp package does for the mode, without
// compileRule: the regexp whose FindAll the matches found in turn must
// equal. It returns nil if src is not valid in that syntax.
func reference(src string, syntax Syntax, longest bool) *regexp.Regexp {
	compile := regexp.Compile
	if syntax == SyntaxPOSIX {
		compile = regexp.CompilePOSIX
	}
	re, err := compile(src)
	if err != nil {
		return nil
	}
	if longest {
		re.Longest()
	}
	return re
}

// checkInTurn checks that the matches of src in in, found in turn, are
// those that FindAllStringSubmatchIndex finds, in the given mode. It
// reports false if src is not valid in that syntax.
func checkInTurn(t *testing.T, src, in string, syntax Syntax, longest bool) bool {
	t.Helper()
	re := reference(src, syntax, longest)
	if re == nil || src == "" { // New rejects an empty pattern
		return false
	}
	r, err := New(Rules{Patterns: []PatternRule{{Name: "p", Pattern: src, Syntax: syntax, Longest: longest}}})
	if err != nil {
		t.Fatalf("%q compiles alone, but New fails: %v", src, err)
	}
	want := re.FindAllStringSubmatchIndex(in, -1)
	var got [][]int
	rs := ruleSearch{r: r, k: 0, t: in, limit: 1 << 40}
	if !rs.each(func(m []int) bool { got = append(got, m); return true }) {
		t.Fatalf("%q: allowance ran out", src)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%q (syntax %d, longest %v) on %q:\n got %v\nwant %v", src, syntax, longest, in, got, want)
	}
	return true
}

// TestSearchInTurnAsFindAll checks that the matches found in turn, one
// search after another, are those that FindAllStringSubmatchIndex finds,
// in both syntaxes and both matching modes, for patterns that look at the
// text before or after a match (^, $, \A, \z, \b, \B, with and without
// (?m)), that match line breaks or not ((?s), POSIX's .), empty matches,
// multi-line text, invalid UTF-8, and text on both sides of the length up
// to which a search is charged whole.
func TestSearchInTurnAsFindAll(t *testing.T) {
	patterns := []string{
		`key`, `\bkey\b`, `\Bkey`, `\b-x`, `\B-x`, `^a`, `(?m)^a`, `\Aa`, `a$`, `(?m)a$`, `a\z`,
		`^`, `$`, `^$`, `(?m)^$`, `^a.*$`, `(?s)^a.*$`, `(?m)^(a.*)$`, `^token=(.*)`, `.*`, `(?s).*`,
		`a*`, `x*|b`, `(a)|b`, `(a)(z)?|(b)`, `a.*z|(b)`, `(?i)K`, `(?U)a+`, `é+`, `.`,
		`\Qa.`, `(?s).{3}`, `[^a]`, `\b`, `\B`, `(?:)`, `a|ab`, `(a|ab)(c|bcd)`, `[[:alpha:]]+$`,
	}
	unit := "a-x key akey kEy\nab a\xffa\xe2\x82a éé -xa a\n\ntoken=1\nabcd\n"
	inputs := []string{"", "a", "\n", "a\n", unit, strings.Repeat(unit, 3), strings.Repeat(unit, 12)}
	for _, src := range patterns {
		valid := false
		for _, m := range modes {
			for _, in := range inputs {
				if checkInTurn(t, src, in, m.syntax, m.longest) {
					valid = true
				}
			}
		}
		if !valid {
			t.Errorf("%q is valid in no syntax", src)
		}
	}
}

// FuzzSearchInTurn checks the matches found in turn against FindAll for
// patterns built from a small grammar, in both syntaxes and both matching
// modes, on fuzzed text.
func FuzzSearchInTurn(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3}, "a\nab\n", uint8(2))
	f.Add([]byte{3, 0, 18, 23, 2, 15}, "token=first\ntoken=x", uint8(2))
	f.Add([]byte{5, 6, 11, 3, 14}, "a-b ab\xff\n", uint8(1))
	f.Add([]byte{9, 3, 0, 4, 18, 1}, "a\n\nb a\n", uint8(0))
	f.Fuzz(func(t *testing.T, prog []byte, in string, mode uint8) {
		if len(prog) > 24 || len(in) > 600 {
			return
		}
		m := modes[int(mode)%len(modes)]
		checkInTurn(t, grammar(prog), in, m.syntax, m.longest)
	})
}

// grammar returns the pattern that prog spells, one piece per byte: atoms
// (literals, classes, anchors and assertions), flags, repetitions,
// alternation and groups, kept balanced. Many are not valid POSIX, or not
// valid at all, and are skipped.
func grammar(prog []byte) string {
	pieces := []string{
		"a", "b", ".", "^", "$", `\b`, `\B`, `\A`, `\z`, "(?m)", "(?s)", "(?i)", "[ab]", "[^a]",
		"\n", "*", "+", "?", "|", "{1,2}", "*?", "(", ")", "-", "=", "(?:",
	}
	var b strings.Builder
	open := 0
	for _, c := range prog {
		p := pieces[int(c)%len(pieces)]
		switch p {
		case "(", "(?:":
			open++
		case ")":
			if open == 0 {
				continue
			}
			open--
		}
		b.WriteString(p)
	}
	b.WriteString(strings.Repeat(")", open))
	return b.String()
}
