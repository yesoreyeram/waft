package resilience

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/yesoreyeram/waft/faults"
)

func TestCodesAreValid(t *testing.T) {
	templates := map[string]*faults.Error{
		CodeInvalidConfig:        ErrInvalidConfig,
		CodeCircuitOpen:          ErrCircuitOpen,
		CodeBulkheadFull:         ErrBulkheadFull,
		CodeRateLimited:          ErrRateLimited,
		CodeRetryBudgetExhausted: ErrRetryBudgetExhausted,
		CodeRetriesExhausted:     ErrRetriesExhausted,
	}
	for code, tmpl := range templates {
		if err := faults.ValidateCode(code); err != nil {
			t.Errorf("ValidateCode(%q): %v", code, err)
		}
		if tmpl.Code != code || tmpl.Message == "" || !tmpl.Category.Valid() {
			t.Errorf("template %q = %+v", code, tmpl)
		}
	}
	wantCat := map[*faults.Error]faults.Category{
		ErrInvalidConfig: faults.Invalid,
		ErrCircuitOpen:   faults.Retryable,
		ErrBulkheadFull:  faults.Limit,
		ErrRateLimited:   faults.Limit,
	}
	for tmpl, cat := range wantCat {
		if tmpl.Category != cat {
			t.Errorf("%s category = %s, want %s", tmpl.Code, tmpl.Category, cat)
		}
	}
}

type hint time.Duration

func (h hint) Error() string             { return "hinted" }
func (h hint) RetryAfter() time.Duration { return time.Duration(h) }

func TestRetryAfter(t *testing.T) {
	if WithRetryAfter(nil, time.Second) != nil {
		t.Fatal("WithRetryAfter(nil) != nil")
	}
	base := errors.New("base")
	tests := []struct {
		name   string
		err    error
		want   time.Duration
		wantOK bool
	}{
		{"nil", nil, 0, false},
		{"none", base, 0, false},
		{"direct", WithRetryAfter(base, time.Second), time.Second, true},
		{"zero", WithRetryAfter(base, 0), 0, true},
		{"negative stored as zero", WithRetryAfter(base, -time.Second), 0, true},
		{"wrapped", fmt.Errorf("x: %w", WithRetryAfter(base, 2*time.Second)), 2 * time.Second, true},
		{"outermost wins", WithRetryAfter(WithRetryAfter(base, time.Second), 3*time.Second), 3 * time.Second, true},
		{"custom", fmt.Errorf("x: %w", hint(4*time.Second)), 4 * time.Second, true},
		{"custom negative", hint(-1), 0, false},
		{"joined", errors.Join(base, hint(5*time.Second)), 5 * time.Second, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, ok := RetryAfterOf(tt.err)
			if d != tt.want || ok != tt.wantOK {
				t.Fatalf("RetryAfterOf = %v, %v; want %v, %v", d, ok, tt.want, tt.wantOK)
			}
		})
	}
	err := WithRetryAfter(errUnavailable, time.Second)
	if err.Error() != errUnavailable.Error() || !errors.Is(err, errUnavailable) || faults.CodeOf(err) != "test.unavailable" {
		t.Fatalf("wrapper hides the error: %v", err)
	}
}

func TestGiveUp(t *testing.T) {
	err := giveUp(ErrRetriesExhausted, errLimit, "detail", context.Canceled)
	if faults.CodeOf(err) != CodeRetriesExhausted || faults.CategoryOf(err) != faults.Limit {
		t.Fatalf("code %s category %s", faults.CodeOf(err), faults.CategoryOf(err))
	}
	if !errors.Is(err, errLimit) || !errors.Is(err, context.Canceled) || !errors.Is(err, ErrRetriesExhausted) {
		t.Fatalf("chain broken: %v", err)
	}
	if faults.PublicMessage(err) != "Limited." {
		t.Fatalf("PublicMessage = %q", faults.PublicMessage(err))
	}
	plain := giveUp(ErrRetriesExhausted, errors.New("raw"), "d", nil)
	if faults.CategoryOf(plain) != faults.Internal {
		t.Fatalf("category = %s", faults.CategoryOf(plain))
	}
}
