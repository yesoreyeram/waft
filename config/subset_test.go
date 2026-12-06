package config

import (
	"errors"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// lineEchoError and lineEchoTypeError fail with errors whose line numbers
// carry a value, as a custom unmarshaler may write them.
type lineEchoError struct{}

func (*lineEchoError) UnmarshalYAML(*yaml.Node) error {
	return errors.New("line 987654321: bad value")
}

type lineEchoTypeError struct{}

func (*lineEchoTypeError) UnmarshalYAML(*yaml.Node) error {
	return &yaml.TypeError{Errors: []string{
		"line 987654321: bad value",
		"line 987654321: cannot unmarshal !!str into int",
		`line 2: mapping key "v" already defined at line 987654321`,
	}}
}

func TestDecodeErrorLinesComeFromTheDocument(t *testing.T) {
	tests := []struct {
		dst        any
		yaml, want string
	}{
		{&struct {
			V lineEchoError `yaml:"v"`
		}{}, "\nv: x\n", errRejected},
		{&struct {
			V lineEchoTypeError `yaml:"v"`
		}{}, "\nv: x\n", errRejected},
		{&struct {
			V map[string][]*lineEchoError `yaml:"v"`
		}{}, "v:\n  a:\n    - x\n", errRejected},
	}
	for _, tt := range tests {
		err := Decode([]byte(tt.yaml), tt.dst)
		if err == nil || err.Error() != tt.want {
			t.Errorf("Decode(%T) = %v, want %q", tt.dst, err, tt.want)
		}
	}
}

func TestDecodeRejectsKeysThatAreNotPlainStrings(t *testing.T) {
	for _, in := range []string{
		"http: { !!binary cG9ydA==: 8080.9 }\n",
		"http: { !!str port: 8080 }\n",
		"http: { !custom port: 8080 }\n",
		"1: x\n",
		"~: x\n",
		"true: x\n",
		"? [a]\n: x\n",
		"? {a: 1}\n: x\n",
		"http: {<<: {!!binary cG9ydA==: 8080.9}}\n",
		"http: {!!merge <<: {port: 2}}\n",
		"x: &k port\nhttp: {*k : 1}\n",
	} {
		cfg := testConfig{HTTP: testHTTP{Port: 1}}
		err := Decode([]byte(in), &cfg)
		want := "line 1: mapping key must be an untagged string"
		if strings.HasPrefix(in, "x:") {
			want = "line 2: mapping key must be an untagged string"
		}
		if err == nil || err.Error() != want || cfg.HTTP.Port != 1 {
			t.Errorf("Decode(%q) = %v, port %d; want %q", in, err, cfg.HTTP.Port, want)
		}
	}
	var cfg testConfig
	// The non-specific tag ! leaves a plain key as it is.
	if err := Decode([]byte("\"name\": a\nhttp: {'port': 2, <<: {! addr: b}}\n"), &cfg); err != nil || cfg.Name != "a" || cfg.HTTP.Port != 2 || cfg.HTTP.Addr != "b" {
		t.Errorf("Decode(quoted keys, merge) = %v, %+v", err, cfg)
	}
}

type keyName string

func TestDecodeRejectsMapKeysThatAreNotStrings(t *testing.T) {
	const in = "m:\n  <<: [{&k a: 4}, {*k : 2.5}]\n"
	tests := []struct {
		dst  any
		want string
	}{
		{&struct {
			M map[*string]int `yaml:"m"`
		}{}, "config: map[*string]int is not supported: map keys must be of type string"},
		{&struct {
			M []map[int]string `yaml:"m"`
		}{}, "config: map[int]string is not supported: map keys must be of type string"},
		{&struct {
			M map[any]int `yaml:"m"`
		}{}, "config: map[interface {}]int is not supported: map keys must be of type string"},
		{&struct{ M map[struct{ ID string }]int }{}, "config: map[struct { ID string }]int is not supported: map keys must be of type string"},
		// yaml.v3 compares merged keys of a named type with the mapping's
		// own keys decoded as plain strings, so they never match.
		{&struct {
			M map[keyName]int `yaml:"m"`
		}{}, "config: map[config.keyName]int is not supported: map keys must be of type string"},
	}
	for _, tt := range tests {
		err := Decode([]byte(in), tt.dst)
		if err == nil || err.Error() != tt.want {
			t.Errorf("Decode(%T) = %v, want %q", tt.dst, err, tt.want)
		}
	}
	// Fields yaml.v3 ignores, and types that decode themselves, may hold
	// any map.
	var ok struct {
		Skip   map[int]int `yaml:"-"`
		hidden map[int]int
		Ref    SecretRef `yaml:"ref"`
	}
	if err := Decode([]byte("ref: env://X\n"), &ok); err != nil || ok.hidden != nil || ok.Skip != nil {
		t.Errorf("Decode(ignored maps) = %v", err)
	}
}

// inlineUnmarshaler is inlined but decodes itself, so yaml.v3 does not
// give its fields to the enclosing struct.
type inlineUnmarshaler struct {
	Weight int `yaml:"weight"`
}

func (*inlineUnmarshaler) UnmarshalYAML(*yaml.Node) error { return nil }

type innerInlineMap struct {
	Rest map[string]int `yaml:",inline"`
}

type outerInlineMap struct {
	In     innerInlineMap `yaml:",inline"`
	Weight float64        `yaml:"weight"`
}

func TestDecodeInlineFieldsAsYAMLv3(t *testing.T) {
	var u struct {
		U      inlineUnmarshaler `yaml:",inline"`
		Weight float64           `yaml:"weight"`
	}
	if err := Decode([]byte("weight: 2.5\n"), &u); err != nil || u.Weight != 2.5 {
		t.Errorf("Decode(inline unmarshaler) = %v, %+v", err, u)
	}
	var m outerInlineMap
	if err := Decode([]byte("weight: 2.5\n"), &m); err != nil || m.Weight != 2.5 {
		t.Errorf("Decode(nested inline map) = %v, %+v", err, m)
	}
	// Only the struct's own inline map takes unknown keys.
	err := Decode([]byte("other: 1\n"), &outerInlineMap{})
	if err == nil || err.Error() != "line 1: field other not found in type config.outerInlineMap" {
		t.Errorf("Decode(unknown key) = %v", err)
	}
}

// hookedRest decodes itself as an ordinary field, but yaml.v3 decodes an
// inline map's values without calling the map type's UnmarshalYAML.
type hookedRest map[string]map[keyName]int

func (*hookedRest) UnmarshalYAML(*yaml.Node) error { return nil }

// legacyInline has only the legacy UnmarshalYAML, which yaml.v3 ignores
// for an inlined struct: it flattens the fields instead.
type legacyInline struct {
	M map[keyName]int `yaml:"m"`
}

func (*legacyInline) UnmarshalYAML(func(any) error) error { return nil }

func TestDecodeChecksInlineContentsDespiteHooks(t *testing.T) {
	const in = "m:\n  <<: {a: 2.5}\n  a: 4\n"
	var inlineMap struct {
		Rest hookedRest `yaml:",inline"`
	}
	if err := Decode([]byte(in), &inlineMap); err == nil || !strings.Contains(err.Error(), "map[config.keyName]int is not supported") {
		t.Errorf("Decode(inline hooked map) = %v, %+v", err, inlineMap)
	}
	var legacy struct {
		L legacyInline `yaml:",inline"`
	}
	if err := Decode([]byte(in), &legacy); err == nil || !strings.Contains(err.Error(), "map[config.keyName]int is not supported") {
		t.Errorf("Decode(inline legacy hook) = %v, %+v", err, legacy)
	}
	// As ordinary fields, both decode themselves and may hold any map.
	var fields struct {
		Rest hookedRest   `yaml:"rest"`
		L    legacyInline `yaml:"l"`
	}
	if err := Decode([]byte("rest: {}\nl: {}\n"), &fields); err != nil {
		t.Errorf("Decode(hooked fields) = %v", err)
	}
}
