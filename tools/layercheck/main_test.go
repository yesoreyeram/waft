package main

import (
	"slices"
	"testing"
)

func TestCheck(t *testing.T) {
	cfg := Config{
		Modules: map[string]int{
			"frame":      0,
			"faults":     0,
			"resilience": 1,
			"extract":    2,
			"extract/jq": 2,
			"connector":  3,
		},
		Tools: []string{"tools/layercheck"},
	}
	const p = modulePrefix

	tests := []struct {
		name    string
		module  string
		deps    []string
		want    []string // dependency names that violate
		wantErr bool
	}{
		{name: "lower layers allowed", module: "connector", deps: []string{p + "frame", p + "resilience", p + "extract"}},
		{name: "non-waft deps ignored", module: "frame", deps: []string{"github.com/other/lib", "std"}},
		{name: "self ignored", module: "frame", deps: []string{p + "frame"}},
		{name: "same layer forbidden", module: "frame", deps: []string{p + "faults"}, want: []string{"faults"}},
		{name: "higher layer forbidden", module: "resilience", deps: []string{p + "connector"}, want: []string{"connector"}},
		{name: "submodule may import parent", module: "extract/jq", deps: []string{p + "extract", p + "frame"}},
		{name: "parent may not import submodule", module: "extract", deps: []string{p + "extract/jq"}, want: []string{"extract/jq"}},
		{name: "tools forbidden", module: "connector", deps: []string{p + "tools/layercheck"}, want: []string{"tools/layercheck"}},
		{name: "undeclared dependency", module: "connector", deps: []string{p + "mystery"}, want: []string{"mystery"}},
		{name: "duplicates reported once", module: "frame", deps: []string{p + "faults", p + "faults"}, want: []string{"faults"}},
		{name: "undeclared module", module: "mystery", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Check(cfg, tt.module, tt.deps)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Check() error = %v, wantErr %v", err, tt.wantErr)
			}
			var deps []string
			for _, v := range got {
				deps = append(deps, v.Dep)
			}
			if !slices.Equal(deps, tt.want) {
				t.Errorf("Check() violations = %v, want %v", deps, tt.want)
			}
		})
	}
}
