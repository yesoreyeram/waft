package faults_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/yesoreyeram/waft/faults"
)

// A module declares its codes once, as exported values, and documents them.
var ErrNotFound = faults.New(faults.NotFound, "store.not_found", "The resource was not found.")

func Example() {
	// A lower layer wraps a low-level error with a category, code and a
	// client-safe message; the internal detail stays in logs.
	lookup := func(id string) error {
		cause := errors.New("sql: no rows in result set")
		return ErrNotFound.WithDetail("dashboard " + id).WithCause(cause)
	}

	err := fmt.Errorf("load dashboard: %w", lookup("abc"))

	fmt.Println(errors.Is(err, ErrNotFound))
	fmt.Println(faults.CategoryOf(err), faults.CodeOf(err), faults.HTTPStatus(err))
	fmt.Println(faults.PublicMessage(err))
	fmt.Println(err)
	// Output:
	// true
	// not_found store.not_found 404
	// The resource was not found.
	// load dashboard: store.not_found: The resource was not found.: dashboard abc: sql: no rows in result set
}

func ExampleWrap() {
	upstream := errors.New("dial tcp 10.0.0.7:443: connection refused")
	err := faults.Wrap(upstream, faults.Retryable, "httpx.unavailable", "The upstream service is unavailable.")

	fmt.Println(faults.IsRetryable(err))
	fmt.Println(faults.PublicMessage(err))
	// Output:
	// true
	// The upstream service is unavailable.
}

func ExampleCategoryOf() {
	for _, err := range []error{
		faults.New(faults.Policy, "policy.denied", "Denied by policy."),
		fmt.Errorf("query: %w", context.DeadlineExceeded),
		context.Canceled,
		errors.New("something unexpected"),
	} {
		fmt.Println(faults.CategoryOf(err), faults.CodeOf(err))
	}
	// Output:
	// policy policy.denied
	// retryable context.deadline_exceeded
	// permanent context.canceled
	// internal internal.unknown
}

func ExampleNewProblem() {
	err := faults.New(faults.Limit, "connector.rate_limited", "The upstream rate limit was reached.").
		WithDetail("github: 5000 requests per hour")

	p := faults.NewProblem(err)
	p.Instance = "/runs/42"

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(p)
	// Output:
	// {
	//   "title": "Too Many Requests",
	//   "status": 429,
	//   "detail": "The upstream rate limit was reached.",
	//   "instance": "/runs/42",
	//   "code": "connector.rate_limited"
	// }
}

func ExampleError_LogValue() {
	err := faults.Wrap(errors.New("EOF"), faults.Retryable, "httpx.read_failed", "").
		WithAttrs(slog.String("connector", "github"))

	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{} // keep the output stable
			}
			return a
		},
	}))
	log.Error("fetch failed", "err", err)
	// Output:
	// level=ERROR msg="fetch failed" err.code=httpx.read_failed err.category=retryable err.cause=EOF err.attrs.connector=github
}

func ExampleValidateCode() {
	fmt.Println(faults.ValidateCode("connector.rate_limited"))
	fmt.Println(faults.ValidateCode("RateLimited"))
	// Output:
	// <nil>
	// faults.invalid_code: invalid error code: code "RateLimited": invalid character at byte 0
}
