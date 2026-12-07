package config

import (
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// diffHook decodes itself from a string; it rejects "bad" and panics on
// "panic", without quoting its input.
type diffHook struct{ S string }

func (h *diffHook) UnmarshalYAML(n *yaml.Node) error {
	if err := n.Decode(&h.S); err != nil {
		return errors.New("diffHook: not a string")
	}
	switch h.S {
	case "bad":
		return errors.New("diffHook: rejected")
	case "panic":
		panic("diffHook: panic")
	}
	return nil
}

// diffText is a TextUnmarshaler that rejects "bad".
type diffText struct{ S string }

func (d *diffText) UnmarshalText(b []byte) error {
	if string(b) == "bad" {
		return errors.New("diffText: rejected")
	}
	d.S = string(b)
	return nil
}

type diffScalars struct {
	S   string        `yaml:"s"`
	I   int           `yaml:"i"`
	I8  int8          `yaml:"i8"`
	I64 int64         `yaml:"i64"`
	U   uint          `yaml:"u"`
	U8  uint8         `yaml:"u8"`
	U64 uint64        `yaml:"u64"`
	F   float64       `yaml:"f"`
	F32 float32       `yaml:"f32"`
	B   bool          `yaml:"b"`
	D   time.Duration `yaml:"d"`
	By  []byte        `yaml:"by"`
}

type diffInline struct {
	N int    `yaml:"n"`
	T string `yaml:"t"`
}

type diffShapes struct {
	Arr        [2]int            `yaml:"arr"`
	Strs       []string          `yaml:"strs"`
	Map        map[string]int    `yaml:"map"`
	Nested     diffScalars       `yaml:"nested"`
	Ptr        *int              `yaml:"ptr"`
	PNested    **diffInline      `yaml:"pnested"`
	List       []diffInline      `yaml:"list"`
	Grid       [][2]float64      `yaml:"grid"`
	Deep       map[string][]bool `yaml:"deep"`
	diffInline `yaml:",inline"`
	Rest       map[string]string `yaml:",inline"`
}

type diffOpaque struct {
	Raw    yaml.Node            `yaml:"raw"`
	Raws   []yaml.Node          `yaml:"raws"`
	Any    any                  `yaml:"any"`
	Anys   map[string]any       `yaml:"anys"`
	Hook   diffHook             `yaml:"hook"`
	Hooks  map[string]*diffHook `yaml:"hooks"`
	Text   diffText             `yaml:"text"`
	Texts  []diffText           `yaml:"texts"`
	Ref    SecretRef            `yaml:"ref"`
	Secret Sensitive            `yaml:"secret"`
	Stamp  time.Time            `yaml:"stamp"`
	Str    fmt.Stringer         `yaml:"str"`
	I      int                  `yaml:"i"`
}

// diffTypes are the destinations of FuzzDecodeMatchesYAMLv3. hookFree
// marks those with no custom unmarshaler, for which every failure must be
// reported with a line.
var diffTypes = []struct {
	name     string
	new      func() any
	hookFree bool
}{
	{"scalars", func() any { return new(diffScalars) }, true},
	{"shapes", func() any { return new(diffShapes) }, true},
	{"opaque", func() any { return new(diffOpaque) }, false},
	{"config", func() any { return new(testConfig) }, false},
	{"map", func() any { return new(map[string]diffInline) }, true},
	{"array", func() any { return new([2]string) }, true},
	{"any", func() any { return new(any) }, true},
	{"int", func() any { return new(int) }, true},
}

// Keys and values that the generator writes, chosen to hit the fields of
// diffTypes and the edges of yaml.v3's scalar rules.
var (
	genKeys = []string{"s", "i", "i8", "i64", "u", "u8", "u64", "f", "f32", "b", "d", "by",
		"arr", "strs", "map", "nested", "ptr", "pnested", "list", "grid", "deep", "n", "t",
		"raw", "raws", "any", "anys", "hook", "hooks", "text", "texts", "ref", "secret", "stamp", "str",
		"line", "kind", "bogus", "a", "b", "<<", "\"<<\"", "'i'"}
	genScalars = []string{"1", "-1", "0", "0x10", "0o17", "1_000", "300", "255", "256", "-129",
		"18446744073709551615", "9223372036854775807", "1.5", "8080.0", "1e3", ".nan", ".inf", "-.inf",
		"~", "null", "", "true", "false", "yes", "on", "off", "y", "x", "\"1\"", "'a b'", "\"\"",
		"5s", "1h30m", "!!int 3", "!!str 3", "!!float 1", "!!bool true", "!!null ~", "!!binary aGk=",
		"!!binary '!'", "!!int x", "!custom x", "2001-12-14", "2001-12-14T21:59:43Z",
		"bad", "panic", "env://X", "hunter2", "|\n  block\n"}
)

// genYAML turns b into a YAML document in flow style, so that the fuzzer's
// mutations stay mostly well formed.
func genYAML(b []byte) string {
	g := &gen{b: b}
	var sb strings.Builder
	g.value(&sb, 0, true)
	return sb.String()
}

type gen struct {
	b       []byte
	anchors int
}

func (g *gen) next(n int) int {
	if len(g.b) == 0 || n == 0 {
		return 0
	}
	c := int(g.b[0])
	g.b = g.b[1:]
	return c % n
}

func (g *gen) value(sb *strings.Builder, depth int, top bool) {
	choice := g.next(8)
	if top {
		choice = 0
	}
	if depth > 3 && choice < 3 {
		choice = 3
	}
	if choice >= 5 && g.anchors > 0 {
		fmt.Fprintf(sb, "*a%d", g.next(g.anchors))
		return
	}
	if choice == 4 {
		g.anchors++
		fmt.Fprintf(sb, "&a%d ", g.anchors-1)
		choice = g.next(4)
		if depth > 3 {
			choice = 3
		}
	}
	switch choice {
	case 0, 1:
		sb.WriteString("{")
		for i := range g.next(5) {
			if i > 0 {
				sb.WriteString(", ")
			}
			sb.WriteString(genKeys[g.next(len(genKeys))])
			sb.WriteString(": ")
			g.value(sb, depth+1, false)
		}
		sb.WriteString("}")
	case 2:
		sb.WriteString("[")
		for i := range g.next(4) {
			if i > 0 {
				sb.WriteString(", ")
			}
			g.value(sb, depth+1, false)
		}
		sb.WriteString("]")
	default:
		s := genScalars[g.next(len(genScalars))]
		if strings.HasPrefix(s, "|") {
			s = "\"block\\n\""
		}
		sb.WriteString(s)
	}
}

// documentedRejection reports whether Decode may reject data although
// yaml.v3 accepts it: for a second document, a mapping key that is not an
// untagged string, a duplicate key, a document over the limits, an alias
// inside its own anchor, or a float
// for an integer.
func documentedRejection(data string, err error) bool {
	dec := yaml.NewDecoder(strings.NewReader(data))
	var root, extra yaml.Node
	if dec.Decode(&root) == nil && !errors.Is(dec.Decode(&extra), io.EOF) {
		return true
	}
	if badKeys(&root) {
		return true
	}
	var de *DecodeError
	if !errors.As(err, &de) {
		return false
	}
	for _, p := range de.Problems {
		if p != errTooComplex && p != errSelfAlias && !strings.Contains(p, "cannot unmarshal !!float into ") {
			return false
		}
	}
	return true
}

func badKeys(n *yaml.Node) bool {
	if n.Kind == yaml.MappingNode {
		seen := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || k.Style&yaml.TaggedStyle != 0 || (k.ShortTag() != "!!str" && !isMerge(k)) || seen[k.Value] {
				return true
			}
			seen[k.Value] = true
		}
	}
	for _, c := range n.Content {
		if badKeys(c) {
			return true
		}
	}
	return false
}

// yamlv3Decode decodes data into dst as yaml.v3 does on its own, turning
// a panic into an error. Empty input is not an error.
func yamlv3Decode(data string, dst any) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	dec := yaml.NewDecoder(strings.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(dst); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// sameValue compares decoded values like reflect.DeepEqual, except that
// NaN equals NaN. It compares every field, unexported ones included, so a
// difference in a Sensitive or SecretRef value is never hidden the way
// comparing their redacted encodings would hide it.
func sameValue(a, b any) bool {
	return equalNaN(reflect.ValueOf(a), reflect.ValueOf(b))
}

func equalNaN(a, b reflect.Value) bool {
	if a.IsValid() != b.IsValid() {
		return false
	}
	if !a.IsValid() {
		return true
	}
	if a.Type() != b.Type() {
		return false
	}
	switch a.Kind() {
	case reflect.Float32, reflect.Float64:
		x, y := a.Float(), b.Float()
		return x == y || (x != x && y != y)
	case reflect.Pointer, reflect.Interface:
		if a.IsNil() || b.IsNil() {
			return a.IsNil() == b.IsNil()
		}
		return equalNaN(a.Elem(), b.Elem())
	case reflect.Slice:
		if a.IsNil() != b.IsNil() {
			return false
		}
		fallthrough
	case reflect.Array:
		if a.Len() != b.Len() {
			return false
		}
		for i := range a.Len() {
			if !equalNaN(a.Index(i), b.Index(i)) {
				return false
			}
		}
		return true
	case reflect.Map:
		if a.IsNil() != b.IsNil() || a.Len() != b.Len() {
			return false
		}
		for it := a.MapRange(); it.Next(); {
			bv := b.MapIndex(it.Key())
			if !bv.IsValid() || !equalNaN(it.Value(), bv) {
				return false
			}
		}
		return true
	case reflect.Struct:
		for i := range a.NumField() {
			if !equalNaN(a.Field(i), b.Field(i)) {
				return false
			}
		}
		return true
	case reflect.Func, reflect.Chan, reflect.UnsafePointer:
		return a.Pointer() == b.Pointer()
	}
	return a.Equal(b) // the remaining kinds are comparable
}

func checkDifferential(t *testing.T, data string, sel uint8) {
	t.Helper()
	dt := diffTypes[int(sel)%len(diffTypes)]
	ours, theirs := dt.new(), dt.new()
	errOurs := Decode([]byte(data), ours)
	errTheirs := yamlv3Decode(data, theirs)
	switch {
	case errOurs == nil && errTheirs != nil:
		t.Fatalf("%s: Decode accepted %q, yaml.v3: %v", dt.name, data, errTheirs)
	case errOurs != nil && errTheirs == nil && !documentedRejection(data, errOurs):
		t.Fatalf("%s: Decode rejected %q, yaml.v3 accepted it: %v", dt.name, data, errOurs)
	case errOurs == nil && !sameValue(ours, theirs):
		t.Fatalf("%s: Decode(%q) = %#v, yaml.v3 = %#v", dt.name, data, ours, theirs)
	}
	if errOurs == nil {
		return
	}
	var de *DecodeError
	if errors.As(errOurs, &de) && slices.Equal(de.Problems, []string{errAliasing}) {
		// Found while decoding, after dst may have been partly set; both
		// decoders refuse the document.
		if errTheirs == nil {
			t.Fatalf("%s: Decode(%q) reported excessive aliasing, yaml.v3 accepted it", dt.name, data)
		}
	} else if errors.As(errOurs, &de) && slices.Equal(de.Problems, []string{errRejected}) {
		if dt.hookFree {
			t.Fatalf("%s: Decode(%q) found no line for a type without custom unmarshalers; yaml.v3: %v", dt.name, data, errTheirs)
		}
	} else if !sameValue(ours, dt.new()) {
		t.Fatalf("%s: Decode(%q) = %v changed dst", dt.name, data, errOurs)
	}
}

// FuzzDecodeMatchesYAMLv3 checks that Decode accepts what yaml.v3 accepts
// with KnownFields, apart from its documented rules, and decodes the same
// values; that a rejected document leaves dst unchanged unless custom code
// rejected it; and that without custom unmarshalers every rejection has a
// line.
func FuzzDecodeMatchesYAMLv3(f *testing.F) {
	for i := range diffTypes {
		sel := uint8(i)
		for _, s := range []string{
			// The FuzzDecode corpus.
			"name: a\nhttp:\n  port: 1\n  timeout: 5s\n  origins: [a, b]\ndb:\n  password: env://X\n",
			"bogus: 1\n", "a: &x [*x]\n", "---\n---\n", "http:\n  port: 8080.9\n", "db:\n  password: *x\n",
			"http:\n  port: '`s3`cr3t'\n", "http: &h {port: 1, port: 2, <<: *h}\n",
			// The review findings.
			"hook: panic\ntext: s3cr3t\n", "arr: [1]\ni: nope\n", "raw: {line: 2.5}\nraws: [{kind: x}]\n",
			"hook: x\ni: nope\n", "a: [x]\nb: nope\n",
			// Found by fuzzing: an alias inside its own anchor, in a yaml.Node.
			"{raw: &a0 {u8: *a0}}",
			// yaml.v3's alias limit, found while decoding (see Decode).
			"a: &a [" + strings.Repeat("1, ", 500) + "1]\nany: [" + strings.Repeat("*a, ", 200) + "*a]\n",
			// Shapes.
			"arr: [1, 2]\nstrs: [a, 1]\nmap: {a: 1}\nnested: {i: 1, f: 1}\nptr: 3\npnested: {n: 1}\nn: 2\nother: x\n",
			"list: [{n: 1}, ~]\ngrid: [[1, 2.5]]\ndeep: {a: [yes, ~]}\n",
			"m: &m {n: 1}\nx: {<<: *m}\n", "x: {<<: [*m]}\n", "{<<: 1}\n", "{<<: [1]}\n",
			"a: &s [{n: 1}]\nb: {<<: *s}\n", "[1, 2]\n", "[1]\n", "1\n", "1.0\n", "~\n", "",
			"any: {a: [1, 2.5]}\nanys: {b: !!binary '!'}\n", "str: x\n", "str: ~\n",
			"stamp: 2001-12-14\n", "stamp: x\n", "ref: hunter2\n", "secret: [1]\n", "secret: ~\n",
			"texts: [bad]\n", "hooks: {a: bad}\n", "by: !!binary aGk=\n", "u8: 256\n", "d: 5\n",
		} {
			f.Add(s, sel, false)
		}
	}
	f.Add("\x00\x05\x01\x02\x03\x04\x05\x06\x07", uint8(1), true)
	f.Fuzz(func(t *testing.T, data string, sel uint8, structured bool) {
		if structured {
			data = genYAML([]byte(data))
		}
		checkDifferential(t, data, sel)
	})
}
