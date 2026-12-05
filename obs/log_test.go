package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"
)

func TestWithAttrs(t *testing.T) {
	tests := []struct {
		name string
		ctx  func() context.Context
		want map[string]string
		keys []string // expected order
	}{
		{
			name: "empty",
			ctx:  context.Background,
		},
		{
			name: "no attrs leaves context unchanged",
			ctx:  func() context.Context { return WithAttrs(context.Background()) },
		},
		{
			name: "typed helpers",
			ctx: func() context.Context {
				ctx := WithRunID(context.Background(), "r1")
				ctx = WithNodeID(ctx, "n1")
				ctx = WithTenant(ctx, "t1")
				return WithCaller(ctx, "u1")
			},
			keys: []string{AttrRunID, AttrNodeID, AttrTenant, AttrCaller},
			want: map[string]string{AttrRunID: "r1", AttrNodeID: "n1", AttrTenant: "t1", AttrCaller: "u1"},
		},
		{
			name: "empty values are ignored",
			ctx: func() context.Context {
				ctx := WithRunID(context.Background(), "")
				ctx = WithNodeID(ctx, "")
				ctx = WithTenant(ctx, "")
				return WithCaller(ctx, "")
			},
		},
		{
			name: "later value replaces earlier",
			ctx: func() context.Context {
				ctx := WithRunID(context.Background(), "r1")
				ctx = WithNodeID(ctx, "n1")
				return WithRunID(ctx, "r2")
			},
			keys: []string{AttrNodeID, AttrRunID},
			want: map[string]string{AttrRunID: "r2", AttrNodeID: "n1"},
		},
		{
			name: "duplicates within one call keep the last",
			ctx: func() context.Context {
				return WithAttrs(context.Background(), slog.String("a", "1"), slog.String("b", "2"), slog.String("a", "3"))
			},
			keys: []string{"b", "a"},
			want: map[string]string{"a": "3", "b": "2"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := AttrsFrom(tt.ctx())
			if len(got) != len(tt.keys) {
				t.Fatalf("got %d attrs %v, want %d", len(got), got, len(tt.keys))
			}
			for i, a := range got {
				if a.Key != tt.keys[i] {
					t.Errorf("attr %d key = %q, want %q", i, a.Key, tt.keys[i])
				}
				if a.Value.String() != tt.want[a.Key] {
					t.Errorf("attr %q = %q, want %q", a.Key, a.Value.String(), tt.want[a.Key])
				}
			}
		})
	}
}

func TestWithAttrsKeepsUnnamedGroups(t *testing.T) {
	ctx := WithAttrs(context.Background(),
		slog.Group("", slog.String("a", "1")),
		slog.Group("", slog.String("b", "2")))
	ctx = WithAttrs(ctx, slog.Group("", slog.String("c", "3")))
	got := AttrsFrom(ctx)
	if len(got) != 3 {
		t.Fatalf("got %d attrs, want 3: %v", len(got), got)
	}
	for i, want := range []string{"a", "b", "c"} {
		if k := got[i].Value.Group()[0].Key; k != want {
			t.Errorf("attr %d holds %q, want %q", i, k, want)
		}
	}
}

func TestWithAttrsDoesNotModifyParent(t *testing.T) {
	parent := WithRunID(context.Background(), "r1")
	_ = WithNodeID(parent, "n1")
	got := AttrsFrom(parent)
	got[0] = slog.String("x", "y") // modifying the copy must not leak
	if again := AttrsFrom(parent); len(again) != 1 || again[0].Key != AttrRunID {
		t.Fatalf("parent attrs changed: %v", again)
	}
}

func spanContext(t *testing.T) trace.SpanContext {
	t.Helper()
	tid, _ := trace.TraceIDFromHex("0102030405060708090a0b0c0d0e0f10")
	sid, _ := trace.SpanIDFromHex("0102030405060708")
	return trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled})
}

func TestNewLoggerJSON(t *testing.T) {
	ctxWithSpan := trace.ContextWithSpanContext(context.Background(), spanContext(t))
	tests := []struct {
		name    string
		opts    Options
		ctx     context.Context
		log     func(*slog.Logger, context.Context)
		want    map[string]any
		absent  []string
		noLines bool
	}{
		{
			name:   "plain",
			ctx:    context.Background(),
			log:    func(l *slog.Logger, ctx context.Context) { l.InfoContext(ctx, "hello", "k", "v") },
			want:   map[string]any{"msg": "hello", "k": "v", "level": "INFO"},
			absent: []string{AttrTraceID, AttrSpanID, AttrRunID},
		},
		{
			name: "context attrs and trace ids",
			opts: Options{Attrs: []slog.Attr{slog.String("service", "waft")}},
			ctx:  WithTenant(WithRunID(ctxWithSpan, "r1"), "t1"),
			log:  func(l *slog.Logger, ctx context.Context) { l.InfoContext(ctx, "hello") },
			want: map[string]any{
				"service":   "waft",
				AttrRunID:   "r1",
				AttrTenant:  "t1",
				AttrTraceID: "0102030405060708090a0b0c0d0e0f10",
				AttrSpanID:  "0102030405060708",
			},
		},
		{
			name:    "below level is dropped",
			opts:    Options{Level: slog.LevelWarn},
			ctx:     context.Background(),
			log:     func(l *slog.Logger, ctx context.Context) { l.InfoContext(ctx, "hidden") },
			noLines: true,
		},
		{
			name: "with attrs and group",
			ctx:  WithRunID(context.Background(), "r1"),
			log: func(l *slog.Logger, ctx context.Context) {
				l.With("a", "b").WithGroup("g").InfoContext(ctx, "grouped", "k", "v")
			},
			want: map[string]any{"a": "b", "g": map[string]any{"k": "v", AttrRunID: "r1"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			tt.opts.Writer = &buf
			tt.log(NewLogger(tt.opts), tt.ctx)
			if tt.noLines {
				if buf.Len() != 0 {
					t.Fatalf("expected no output, got %q", buf.String())
				}
				return
			}
			var got map[string]any
			if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
				t.Fatalf("invalid JSON %q: %v", buf.String(), err)
			}
			for k, v := range tt.want {
				if !equalJSON(got[k], v) {
					t.Errorf("%s = %v, want %v", k, got[k], v)
				}
			}
			for _, k := range tt.absent {
				if _, ok := got[k]; ok {
					t.Errorf("unexpected key %s", k)
				}
			}
		})
	}
}

func equalJSON(a, b any) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return bytes.Equal(ja, jb)
}

func TestNewLoggerText(t *testing.T) {
	var buf bytes.Buffer
	l := NewLogger(Options{Format: FormatText, Writer: &buf})
	l.InfoContext(WithRunID(context.Background(), "r1"), "hello")
	out := buf.String()
	for _, want := range []string{"msg=hello", AttrRunID + "=r1"} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q does not contain %q", out, want)
		}
	}
}

func TestNewLoggerDefaultWriter(t *testing.T) {
	l := NewLogger(Options{Level: slog.LevelError + 100})
	if l.Enabled(context.Background(), slog.LevelError) {
		t.Fatal("level not applied")
	}
}

func TestFormatString(t *testing.T) {
	tests := []struct {
		f    Format
		want string
	}{
		{FormatJSON, "json"},
		{FormatText, "text"},
		{Format(42), "json"},
	}
	for _, tt := range tests {
		if got := tt.f.String(); got != tt.want {
			t.Errorf("Format(%d).String() = %q, want %q", int(tt.f), got, tt.want)
		}
	}
}

func TestContextHandlerDoesNotModifyRecord(t *testing.T) {
	var buf bytes.Buffer
	h := NewContextHandler(slog.NewJSONHandler(&buf, nil))
	r := slog.NewRecord(time.Time{}, slog.LevelInfo, "m", 0)
	if err := h.Handle(WithRunID(context.Background(), "r1"), r); err != nil {
		t.Fatal(err)
	}
	if r.NumAttrs() != 0 {
		t.Fatalf("record was modified: %d attrs", r.NumAttrs())
	}
}
