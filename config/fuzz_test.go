package config

import (
	"strings"
	"testing"
)

func FuzzParseSecretRef(f *testing.F) {
	for _, s := range []string{"env://A", "file:///run/x", "vault://a/b#k", "hunter2", "vault://a#b#c", "file:///a/../b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		ref, err := ParseSecretRef(s)
		if err != nil {
			if err != ErrInvalidSecretRef || ref != "" {
				t.Fatalf("ParseSecretRef(%q) = %q, %v", s, ref, err)
			}
			if got := SecretRef(s).String(); got != "" && got != "[invalid secret reference]" {
				t.Fatalf("invalid reference prints as %q", got)
			}
			return
		}
		if ref.String() != s || ref.Scheme() == "" || !strings.HasPrefix(s, ref.Scheme()+"://") {
			t.Fatalf("valid %q: string %q, scheme %q", s, ref.String(), ref.Scheme())
		}
	})
}

func FuzzDecode(f *testing.F) {
	f.Add("name: a\nhttp:\n  port: 1\n  timeout: 5s\n  origins: [a, b]\ndb:\n  password: env://X\n")
	f.Add("bogus: 1\n")
	f.Add("a: &x [*x]\n")
	f.Add("---\n---\n")
	f.Add("http:\n  port: 8080.9\n")
	f.Add("db:\n  password: *x\n")
	f.Add("http:\n  port: '`s3`cr3t'\n")
	f.Fuzz(func(t *testing.T, data string) {
		var cfg testConfig
		if err := Decode([]byte(data), &cfg); err != nil {
			// Rebuilt messages never carry the quoted values that yaml.v3
			// puts between backticks or single quotes.
			if strings.ContainsAny(err.Error(), "`'") {
				t.Fatalf("error quotes input: %v", err)
			}
			return
		}
		// Anything accepted holds only valid secret references.
		if cfg.DB.Password != "" && cfg.DB.Password.Validate() != nil {
			t.Fatalf("Decode accepted an invalid secret reference")
		}
		if _, err := Describe(cfg); err != nil {
			t.Fatalf("Describe: %v", err)
		}
	})
}

func FuzzEnvApply(f *testing.F) {
	f.Add("8080", "true", "5s", "a,b", "env://X")
	f.Add("x", "maybe", "5", ",,", "secret")
	f.Fuzz(func(t *testing.T, n, b, d, list, ref string) {
		var cfg testConfig
		env := Env{"N": &cfg.HTTP.Port, "B": &cfg.HTTP.Debug, "D": &cfg.HTTP.Timeout, "L": &cfg.HTTP.Origins, "R": &cfg.DB.Password}
		vars := map[string]string{"N": n, "B": b, "D": d, "L": list, "R": ref}
		_ = env.Apply(lookup(vars))
		for _, o := range cfg.HTTP.Origins {
			if o == "" || strings.Contains(o, ",") {
				t.Fatalf("bad list item %q", o)
			}
		}
		if cfg.DB.Password != "" && cfg.DB.Password.Validate() != nil {
			t.Fatal("Apply set an invalid secret reference")
		}
	})
}
