package redact_test

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"

	"github.com/yesoreyeram/waft/redact"
)

func ExampleRedactor_String() {
	r, err := redact.New(redact.DefaultRules())
	if err != nil {
		panic(err)
	}
	fmt.Println(r.String("login failed for alice@example.com: password=hunter2"))
	// Output: login failed for [redacted]: password=[redacted]
}

func ExampleNewHandler() {
	r, err := redact.New(redact.DefaultRules())
	if err != nil {
		panic(err)
	}
	text := slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		// Drop the time so the output is stable.
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey && len(groups) == 0 {
				return slog.Attr{}
			}
			return a
		},
	})
	log := slog.New(redact.NewHandler(text, r))
	log.Info("calling api", "api_key", "k-123", slog.Group("req", "header", "Bearer abcdefgh12345678", "rows", 3))
	// Output: level=INFO msg="calling api" api_key=[redacted] req.header="Bearer [redacted]" req.rows=3
}

func ExampleRedactor_Header() {
	r, err := redact.New(redact.DefaultRules())
	if err != nil {
		panic(err)
	}
	h := http.Header{"Authorization": {"Basic dXNlcjpwYXNz"}, "Accept": {"application/json"}}
	safe := r.Header(h)
	fmt.Println(safe.Get("Authorization"), safe.Get("Accept"))
	// Output: [redacted] application/json
}

func ExampleRedactor_URL() {
	r, err := redact.New(redact.DefaultRules())
	if err != nil {
		panic(err)
	}
	u, _ := url.Parse("https://bob:hunter2@api.example.com/v1?access_token=abc&page=2")
	fmt.Println(r.URL(u))
	// Output: https://bob:%5Bredacted%5D@api.example.com/v1?access_token=[redacted]&page=2
}

func ExampleRedactor_Error() {
	r, err := redact.New(redact.DefaultRules())
	if err != nil {
		panic(err)
	}
	fmt.Println(r.Error(errors.New("dial postgres://app:hunter2@db:5432/app: timeout")))
	// Output: dial postgres://app:[redacted]@db:5432/app: timeout
}

func ExampleWithHashKey() {
	r, err := redact.New(redact.DefaultRules(), redact.WithHashKey([]byte("keep-this-key-secret")))
	if err != nil {
		panic(err)
	}
	a := r.String("alice@example.com")
	b := r.String("alice@example.com")
	fmt.Println(a == b, len(a))
	// Output: true 19
}

func ExampleRules() {
	rules := redact.DefaultRules()
	rules.Keys = append(rules.Keys, redact.KeyRule{Name: "ssn", Class: redact.ClassPII})
	rules.Patterns = append(rules.Patterns, redact.PatternRule{
		Name:   "internal-ticket",
		Class:  redact.ClassSecret,
		Regexp: regexp.MustCompile(`TKT-(\d+)`),
	})
	r, err := redact.New(rules)
	if err != nil {
		panic(err)
	}
	fmt.Println(r.SensitiveKey("customer_ssn"), r.String("see TKT-1234"))
	// Output: true see TKT-[redacted]
}

func ExampleWithClasses() {
	r, err := redact.New(redact.DefaultRules(), redact.WithClasses(redact.ClassSecret))
	if err != nil {
		panic(err)
	}
	fmt.Println(r.String("alice@example.com token=abc"))
	// Output: alice@example.com token=[redacted]
}
