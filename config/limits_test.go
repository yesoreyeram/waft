package config

import (
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

func TestDecodeManyDuplicateKeysIsLinear(t *testing.T) {
	// yaml.v3 compares every pair of keys and records an error for each
	// duplicate pair: 10,000 copies of one key would make 50 million.
	in := []byte(strings.Repeat("a: 0\n", 10_000))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	err := Decode(in, &map[string]int{})
	elapsed := time.Since(start)
	runtime.ReadMemStats(&after)
	if err == nil || err.Error() != `line 2: mapping key "a" already defined at line 1` {
		t.Errorf("Decode = %v", err)
	}
	if elapsed > 2*time.Second {
		t.Errorf("Decode took %v", elapsed)
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 64<<20 {
		t.Errorf("Decode allocated %d bytes", alloc)
	}
}

func TestDecodeDuplicateKeysAsYAMLv3(t *testing.T) {
	// yaml.v3 compares keys by kind and text, ignoring tags, so these are
	// duplicates: the check must find them before yaml.v3 does.
	for _, in := range []string{
		"!a k: 0\n!b k: 1\n",
		"1: 0\n\"1\": 1\n",
		"? [a]\n: 0\n? [b]\n: 1\n",
		"x: {<<: {a: 1}, <<: {b: 2}}\n",
	} {
		err := Decode([]byte(in), new(any))
		de := (*DecodeError)(nil)
		if !errors.As(err, &de) || len(de.Problems) != 1 || !strings.Contains(err.Error(), "defined at line") {
			t.Errorf("Decode(%q) = %v, want one duplicate key problem", in, err)
		}
	}
	err := Decode([]byte("\"s3 cr3t\": 1\n? [s3cr3t]\n: 2\n\"s3 cr3t\": 3\n"), new(any))
	if err == nil || err.Error() != "line 4: duplicate mapping key, first defined at line 1" {
		t.Errorf("Decode(odd key) = %v", err)
	}
}

func TestDecodeBoundsWork(t *testing.T) {
	var keys strings.Builder
	for i := range 20_000 {
		fmt.Fprintf(&keys, "k%d: 0\n", i)
	}
	aliases := "a: &a [" + strings.Repeat("0, ", 1000) + "0]\nb: [" + strings.Repeat("*a, ", 5000) + "*a]\n"
	for name, in := range map[string]string{"many keys": keys.String(), "many aliases": aliases} {
		start := time.Now()
		err := Decode([]byte(in), new(any))
		if err == nil || err.Error() != errTooComplex {
			t.Errorf("%s: Decode = %v, want %q", name, err, errTooComplex)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("%s: Decode took %v", name, elapsed)
		}
	}
	keys.Reset()
	for i := range 2_000 {
		fmt.Fprintf(&keys, "k%d: %d\n", i, i)
	}
	var m map[string]int
	if err := Decode([]byte(keys.String()), &m); err != nil || len(m) != 2_000 {
		t.Errorf("Decode(2,000 keys) = %v, %d keys", err, len(m))
	}
}

func TestDecodeRejectsFloatsForIntegers(t *testing.T) {
	type dest struct {
		I  int     `yaml:"i"`
		I8 int8    `yaml:"i8"`
		U  uint64  `yaml:"u"`
		F  float64 `yaml:"f"`
	}
	for in, want := range map[string]string{
		"i: 9007199254740993.0\n": "line 1: cannot unmarshal !!float into int",
		"i: 8080.0\n":             "line 1: cannot unmarshal !!float into int",
		"i: 1e3\n":                "line 1: cannot unmarshal !!float into int",
		"i: 8080.5\n":             "line 1: cannot unmarshal !!float into int",
		"i: !!float 8080\n":       "line 1: cannot unmarshal !!float into int",
		"i: .inf\n":               "line 1: cannot unmarshal !!float into int",
		"i8: 1.0\n":               "line 1: cannot unmarshal !!float into int8",
		"u: -.inf\n":              "line 1: cannot unmarshal !!float into uint64",
	} {
		err := Decode([]byte(in), &dest{})
		if err == nil || err.Error() != want {
			t.Errorf("Decode(%q) = %v, want %q", in, err, want)
		}
	}
	var got dest
	if err := Decode([]byte("i: 8080\ni8: 0x10\nu: 1_000\n"), &got); err != nil || got != (dest{I: 8080, I8: 16, U: 1000}) {
		t.Errorf("Decode(integers) = %v, %+v", err, got)
	}
	for in, want := range map[string]float64{"f: 9007199254740993.0\n": 9007199254740992, "f: 8080.0\n": 8080, "f: 1e3\n": 1000, "f: 8080\n": 8080} {
		var got dest
		if err := Decode([]byte(in), &got); err != nil || got.F != want {
			t.Errorf("Decode(%q) = %v, %v", in, err, got.F)
		}
	}
}

func TestCheckerChargesSkippedMergeKeys(t *testing.T) {
	// Every merge after the first repeats the anchor's 100 keys, which the
	// first merge shadows: scanning them must still cost visits.
	keys := make([]string, 100)
	for i := range keys {
		keys[i] = fmt.Sprintf("k%d: 1", i)
	}
	in := "base: &a {" + strings.Join(keys, ", ") + "}\nm: {<<: [" + strings.Repeat("*a, ", 9) + "*a]}\n"
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(in), &root); err != nil {
		t.Fatal(err)
	}
	type dest struct {
		Base map[string]int `yaml:"base"`
		M    map[string]int `yaml:"m"`
	}
	c := checker{budget: 1000}
	c.check(&root, reflect.TypeFor[dest](), nil)
	if !slices.Equal(c.problems, []string{errTooComplex}) {
		t.Errorf("problems = %q", c.problems)
	}
}

func TestDecodeMergedStructKeys(t *testing.T) {
	type key struct {
		ID string `yaml:"id"`
	}
	type dest struct {
		Base  map[key]float64 `yaml:"base"`
		First map[key]int     `yaml:"first"`
		M     map[key]int     `yaml:"m"`
	}
	const anchors = "base: &b\n  ? {id: a}\n  : 2.5\nfirst: &f\n  ? {id: a}\n  : 4\n"
	for _, merge := range []string{"*b", "[*b, *f]"} {
		err := Decode([]byte(anchors+"m:\n  <<: "+merge+"\n"), &dest{})
		if err == nil || err.Error() != "line 3: cannot unmarshal !!float into int" {
			t.Errorf("Decode(<<: %s) = %v", merge, err)
		}
	}
	var got dest
	if err := Decode([]byte(anchors+"m:\n  <<: [*f, *b]\n"), &got); err != nil || got.M[key{"a"}] != 4 {
		t.Errorf("Decode(shadowed struct key) = %v, %+v", err, got.M)
	}
}
