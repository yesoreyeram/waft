package redact

import (
	"context"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"testing"
)

func BenchmarkString(b *testing.B) {
	r := newDefault(b)
	inputs := map[string]string{
		"clean":  "GET /api/v1/datasources/42/query completed in 12ms with 128 rows",
		"secret": "request failed: Authorization Bearer " + testJWT + " for alice@example.com",
	}
	for name, in := range inputs {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(in)))
			for b.Loop() {
				_ = r.String(in)
			}
		})
	}
}

func BenchmarkHandler(b *testing.B) {
	r := newDefault(b)
	loggers := map[string]*slog.Logger{
		"json":          slog.New(slog.NewJSONHandler(io.Discard, nil)),
		"json+redact":   slog.New(NewHandler(slog.NewJSONHandler(io.Discard, nil), r)),
		"json+redact+h": slog.New(NewHandler(slog.NewJSONHandler(io.Discard, nil), newDefault(b, WithHashKey([]byte("k"))))),
	}
	for name, log := range loggers {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				log.LogAttrs(context.Background(), slog.LevelInfo, "query done",
					slog.String("datasource", "prometheus"),
					slog.Int("rows", 128),
					slog.String("authorization", "Bearer abc"),
					slog.String("user", "alice@example.com"),
				)
			}
		})
	}
}

// BenchmarkReRedact re-redacts text that holds many masks already; the cost
// per mask should stay flat as the count grows.
func BenchmarkReRedact(b *testing.B) {
	r := newDefault(b)
	for _, n := range []int{100, 10000} {
		once := r.String(strings.Repeat("password=hunter2 ", n))
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			b.SetBytes(int64(len(once)))
			for b.Loop() {
				_ = r.String(once)
			}
		})
	}
}
