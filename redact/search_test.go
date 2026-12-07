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
	r, err := New(Rules{Patterns: []PatternRule{{Name: "az", Regexp: regexp.MustCompile(`a.*z|(b)`)}}})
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
	r, err := New(Rules{Patterns: []PatternRule{{Name: "az", Regexp: regexp.MustCompile(`a.*z|(b)`)}}})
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

// TestSearchInTurnAsFindAll checks that the matches found in turn, one
// search after another, are those that FindAllStringSubmatchIndex finds,
// for patterns that look at the text before a match (^, \b, \B), empty
// matches, both matching modes, invalid UTF-8, and text on both sides of
// the length up to which a search is charged whole.
func TestSearchInTurnAsFindAll(t *testing.T) {
	patterns := []string{
		`key`, `\bkey\b`, `\Bkey`, `\b-x`, `\B-x`, `^a`, `(?m)^a`, `\Aa`, `a$`, `(?m)a$`,
		`a*`, `x*|b`, `(a)|b`, `(a)(z)?|(b)`, `a.*z|(b)`, `(?i)K`, `(?U)a+`, `é+`, `.`,
		`\Qa.`, `(?s).{3}`, `[^a]`, `\b`, `\B`, `(?:)`,
	}
	unit := "a-x key akey kEy\nab a\xffa\xe2\x82a éé -xa a\n"
	inputs := []string{"", "a", unit, strings.Repeat(unit, 3), strings.Repeat(unit, 20)}
	for _, src := range patterns {
		for _, longest := range []bool{false, true} {
			re := regexp.MustCompile(src)
			if longest {
				re.Longest()
			}
			r, err := New(Rules{Patterns: []PatternRule{{Name: src, Regexp: re}}})
			if err != nil {
				t.Fatalf("%q: %v", src, err)
			}
			for _, in := range inputs {
				want := re.FindAllStringSubmatchIndex(in, -1)
				var got [][]int
				rs := ruleSearch{r: r, k: 0, t: in, limit: 1 << 40}
				if !rs.each(func(m []int) bool { got = append(got, m); return true }) {
					t.Fatalf("%q: allowance ran out", src)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%q (longest %v) on %d bytes:\n got %v\nwant %v", src, longest, len(in), got, want)
				}
			}
		}
	}
}

// TestResumeRegexpMode checks that isLongest, which reads a field the
// regexp package does not export, still finds the matching mode.
func TestResumeRegexpMode(t *testing.T) {
	re := regexp.MustCompile(`a+?`)
	if isLongest(re) {
		t.Fatal("leftmost-first regexp reported as longest")
	}
	re.Longest()
	if !isLongest(re) {
		t.Fatal("leftmost-longest regexp not found")
	}
}
