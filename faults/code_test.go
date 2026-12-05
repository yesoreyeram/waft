package faults_test

import (
	"strings"
	"testing"

	"github.com/yesoreyeram/waft/faults"
)

func TestValidateCode(t *testing.T) {
	tests := []struct {
		code string
		ok   bool
	}{
		{"connector.rate_limited", true},
		{"auth.token_expired", true},
		{"store.sql.deadlock", true},
		{"a.b", true},
		{"v2.x9_", true},
		{faults.CodeUnknown, true},
		{faults.CodeCanceled, true},
		{faults.CodeDeadlineExceeded, true},
		{faults.CodeInvalidCode, true},
		{"a." + strings.Repeat("b", faults.MaxCodeLen-2), true},

		{"", false},
		{"single", false},
		{"a." + strings.Repeat("b", faults.MaxCodeLen-1), false},
		{".a", false},
		{"a.", false},
		{"a..b", false},
		{"A.b", false},
		{"a.B", false},
		{"a.1b", false},
		{"a._b", false},
		{"_a.b", false},
		{"a-b.c", false},
		{"a b.c", false},
		{"a.b\n", false},
		{"é.b", false},
	}
	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			err := faults.ValidateCode(tt.code)
			if (err == nil) != tt.ok {
				t.Fatalf("ValidateCode(%q) = %v, want ok=%v", tt.code, err, tt.ok)
			}
			if err != nil {
				if faults.CodeOf(err) != faults.CodeInvalidCode || faults.CategoryOf(err) != faults.Invalid {
					t.Errorf("error not classified: %v", err)
				}
			}
		})
	}
}

func FuzzValidateCode(f *testing.F) {
	for _, s := range []string{"a.b", "connector.rate_limited", "", ".", "a..b", "A.b", "a.1"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, code string) {
		err := faults.ValidateCode(code)
		if err == nil {
			// Accepted codes must satisfy the documented format.
			if len(code) > faults.MaxCodeLen || !strings.Contains(code, ".") {
				t.Fatalf("accepted %q", code)
			}
			for _, seg := range strings.Split(code, ".") {
				if seg == "" || seg[0] < 'a' || seg[0] > 'z' {
					t.Fatalf("accepted %q", code)
				}
				for _, c := range []byte(seg) {
					if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
						t.Fatalf("accepted %q", code)
					}
				}
			}
			return
		}
		// The error detail is bounded even for huge inputs.
		if len(err.Error()) > 4*faults.MaxCodeLen+256 {
			t.Fatalf("error text too long: %d bytes", len(err.Error()))
		}
	})
}
