package transform_test

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/yesoreyeram/waft/frame"
	"github.com/yesoreyeram/waft/transform"
)

func TestCast(t *testing.T) {
	when := time.Date(2026, 12, 1, 10, 30, 0, 5, time.FixedZone("", 3600))
	tests := []struct {
		name   string
		in     col
		to     frame.Type
		want   []any
		failed int // values turned into nulls
	}{
		{"string to int", c("v", strn, "12", "-3", "x1", nil, frame.Missing), i64n, []any{int64(12), int64(-3), nil, nil, "missing"}, 1},
		{"string to float", c("v", str, "1.5", "NaN", "1e400", "abc"), f64n, []any{1.5, math.NaN(), nil, nil}, 2},
		{"string to bool", c("v", str, "true", "0", "yes"), frame.NullableOf(frame.Bool), []any{true, false, nil}, 1},
		{"string to duration", c("v", str, "1h2m", "-5ms", "1x"), frame.NullableOf(frame.Duration), []any{time.Hour + 2*time.Minute, -5 * time.Millisecond, nil}, 1},
		{"string to time", c("v", str, "2026-12-01T10:30:00.000000005+01:00", "2026-12-01", "0000-01-01T00:00:00+01:00"), frame.NullableOf(frame.Time), []any{when, nil, time.Date(0, 1, 1, 0, 0, 0, 0, time.FixedZone("", 3600))}, 1},
		{"string to bytes", c("v", str, "ab", ""), frame.NonNull(frame.Bytes), []any{[]byte("ab"), []byte{}}, 0},
		{"string to json", c("v", str, `{"a": [1]}`, "nope", "null", `"\ud800"`, `"\ud83d\ude00"`), frame.NullableOf(frame.JSON), []any{`{"a":[1]}`, nil, nil, nil, `"\ud83d\ude00"`}, 3},
		{"bool to string", c("v", frame.NonNull(frame.Bool), true, false), str, []any{"true", "false"}, 0},
		{"int to string", c("v", i64, int64(-7)), str, []any{"-7"}, 0},
		{"float to string", c("v", frame.NonNull(frame.Float64), 0.1, math.Inf(1), math.NaN()), str, []any{"0.1", "+Inf", "NaN"}, 0},
		{"time to string", c("v", frame.NonNull(frame.Time), when), str, []any{"2026-12-01T10:30:00.000000005+01:00"}, 0},
		{"duration to string", c("v", frame.NonNull(frame.Duration), 90*time.Second), str, []any{"1m30s"}, 0},
		{"bytes to string", c("v", frame.NonNull(frame.Bytes), []byte("ok"), []byte{0xff}), strn, []any{"ok", nil}, 1},
		{"json to string", c("v", frame.NonNull(frame.JSON), json.RawMessage(`{ "a" : "<" }`)), str, []any{`{"a":"\u003c"}`}, 0},
		{"float to int", c("v", frame.NonNull(frame.Float64), 3.0, 3.5, math.NaN(), 1e19, -0x1p63), i64n, []any{int64(3), nil, nil, nil, int64(math.MinInt64)}, 3},
		{"int to float", c("v", i64, int64(3)), frame.NonNull(frame.Float64), []any{3.0}, 0},
		{"bool to int", c("v", frame.NonNull(frame.Bool), true, false), i64, []any{int64(1), int64(0)}, 0},
		{"int to bool", c("v", i64, int64(0), int64(-2)), frame.NonNull(frame.Bool), []any{false, true}, 0},
		{"duration to int", c("v", frame.NonNull(frame.Duration), time.Second), i64, []any{int64(1e9)}, 0},
		{"int to duration", c("v", i64, int64(1e9)), frame.NonNull(frame.Duration), []any{time.Second}, 0},
		{"same kind, nullable", c("v", i64, int64(1)), i64n, []any{int64(1)}, 0},
		{"same kind, non-nullable", c("v", i64n, int64(1)), i64, []any{int64(1)}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := build(t, c("id", i64, sliceOf(len(tt.in.vals), func(i int) any { return int64(i) })...), tt.in)
			got, err := transform.Cast(ctx, f, "v", tt.to)
			if err != nil {
				t.Fatal(err)
			}
			v, _ := got.Field("v")
			eq(t, v.Type(), tt.to)
			gotVals := values(t, got, "v")
			for i := range gotVals { // NaN != NaN for DeepEqual
				if x, ok := gotVals[i].(float64); ok && math.IsNaN(x) {
					gotVals[i] = "NaN!"
				}
				if x, ok := tt.want[i].(float64); ok && math.IsNaN(x) {
					tt.want[i] = "NaN!"
				}
				if x, ok := gotVals[i].(time.Time); ok && x.Equal(tt.want[i].(time.Time)) {
					gotVals[i] = tt.want[i]
				}
			}
			eq(t, gotVals, tt.want)
			eq(t, values(t, got, "id"), values(t, f, "id"))
			reasons := got.Meta().Reasons
			if tt.failed == 0 {
				eq(t, len(reasons), 0)
			} else {
				eq(t, len(reasons), 1)
				eq(t, reasons[0].Code, transform.ReasonCastNull)
				eq(t, reasons[0].Count, tt.failed)
			}
		})
	}
}

func TestCastErrors(t *testing.T) {
	f := build(t, c("s", strn, "secret-value", nil), c("n", i64, int64(1), int64(2)), c("ok", str, "1", "secret-value"))
	tests := []struct {
		name  string
		f     *frame.Frame
		field string
		to    frame.Type
		code  string
	}{
		{"nil frame", nil, "s", i64, transform.CodeInvalidArgument},
		{"unknown field", f, "nope", i64, transform.CodeFieldNotFound},
		{"invalid kind", f, "s", frame.Type{}, transform.CodeInvalidArgument},
		{"unsupported", f, "n", frame.NonNull(frame.Time), transform.CodeTypeMismatch},
		{"unsupported bytes", f, "n", frame.NonNull(frame.Bytes), transform.CodeTypeMismatch},
		{"nulls to non-null", f, "s", str, transform.CodeCastFailed},
		{"fails non-null", f, "ok", i64, transform.CodeCastFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := transform.Cast(ctx, tt.f, tt.field, tt.to)
			wantCode(t, err, tt.code, "secret-value")
		})
	}
}
