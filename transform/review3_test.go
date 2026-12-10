package transform_test

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/yesoreyeram/waft/frame"
	"github.com/yesoreyeram/waft/transform"
)

// Regression tests for the third review of the module (PR #65).

// A fieldless frame of math.MaxInt rows is filtered without scanning it.
func TestFilterFieldlessHugeFrame(t *testing.T) {
	got, err := transform.Filter(ctx, hugeFrame(t), transform.Or(),
		transform.WithLimits(transform.Limits{MaxRows: 10}))
	if err != nil {
		t.Fatal(err)
	}
	if got.Len() != 0 {
		t.Fatalf("rows = %d, want 0 for a predicate that is never true", got.Len())
	}
}

// A cast cut by MaxRows keeps the rows before the cut, even when a later row
// would not convert.
func TestCastCapProbeNotConverted(t *testing.T) {
	f := build(t, c("v", frame.NonNull(frame.String), "1", "bad"))
	got, err := transform.Cast(ctx, f, "v", frame.NonNull(frame.Int64),
		transform.WithLimits(transform.Limits{MaxRows: 1}))
	if err != nil {
		t.Fatalf("cast failed on the probe row: %v", err)
	}
	if got.Len() != 1 {
		t.Fatalf("rows = %d, want 1", got.Len())
	}
}

// A timestamp in year 0 at a whole-minute offset is valid as written.
func TestCastYearZeroWithOffset(t *testing.T) {
	f := build(t, c("v", frame.NonNull(frame.String), "0000-01-01T00:00:00+01:00"))
	got, err := transform.Cast(ctx, f, "v", frame.NonNull(frame.Time))
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(0, 1, 1, 0, 0, 0, 0, time.FixedZone("", 3600))
	if v := values(t, got, "v")[0].(time.Time); !v.Equal(want) {
		t.Fatalf("got %v, want %v", v, want)
	}
}

// Without labels, ToWide keeps its value fields even when no row has a time.
func TestToWideNoLabelsEmptyKeepsFields(t *testing.T) {
	f := build(t, c("t", frame.NullableOf(frame.Time), nil), c("v", frame.NullableOf(frame.Float64), 1.0))
	got, err := transform.ToWide(ctx, f, transform.WideSpec{Time: "t", Values: []string{"v"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Field("v"); !ok {
		t.Fatalf("value field lost; fields = %v", got.Schema())
	}
}

// The series of a ToWide without labels counts against MaxFields.
func TestToWideNoLabelsFieldLimit(t *testing.T) {
	f := build(t, c("t", frame.NullableOf(frame.Time), nil), c("v", frame.NullableOf(frame.Float64), 1.0))
	_, err := transform.ToWide(ctx, f, transform.WideSpec{Time: "t", Values: []string{"v"}},
		transform.WithLimits(transform.Limits{MaxFields: 1}))
	if err == nil {
		t.Fatal("two output fields accepted under MaxFields 1")
	}
}

// An overflow error on a series named from a PII label does not quote the name.
func TestOverflowErrorHidesPIIFieldName(t *testing.T) {
	const email = "pii-user@example.com"
	b, err := frame.NewBuilder([]frame.FieldDef{
		{Name: "t", Type: frame.NonNull(frame.Time), Meta: frame.FieldMeta{Role: frame.RoleTime}},
		{Name: "label", Type: frame.NonNull(frame.String), Meta: frame.FieldMeta{Role: frame.RoleDimension, Classification: frame.ClassPII}},
		{Name: "v", Type: frame.NonNull(frame.Int64), Meta: frame.FieldMeta{Role: frame.RoleMetric}},
	})
	if err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, v := range []int64{math.MaxInt64, 1} {
		if err := b.AppendRow(when.Add(time.Duration(i)*time.Second), email, v); err != nil {
			t.Fatal(err)
		}
	}
	f, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	wide, err := transform.ToWide(ctx, f, transform.WideSpec{Time: "t", Labels: []string{"label"}, Values: []string{"v"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = transform.GroupBy(ctx, wide, nil, []transform.Agg{transform.Sum(wide.Schema()[1].Name, "s")})
	if err == nil {
		t.Fatal("overflow not reported")
	}
	if strings.Contains(err.Error(), email) {
		t.Fatalf("error quotes the PII label: %v", err)
	}
}

// A custom classification is not public, so a name built from its label is not quoted.
func TestOverflowErrorHidesCustomClassName(t *testing.T) {
	const email = "pii-user@example.com"
	b, err := frame.NewBuilder([]frame.FieldDef{
		{Name: "t", Type: frame.NonNull(frame.Time), Meta: frame.FieldMeta{Role: frame.RoleTime}},
		{Name: "label", Type: frame.NonNull(frame.String), Meta: frame.FieldMeta{Role: frame.RoleDimension, Classification: frame.Classification("custom")}},
		{Name: "v", Type: frame.NonNull(frame.Int64), Meta: frame.FieldMeta{Role: frame.RoleMetric}},
	})
	if err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, v := range []int64{math.MaxInt64, 1} {
		if err := b.AppendRow(when.Add(time.Duration(i)*time.Second), email, v); err != nil {
			t.Fatal(err)
		}
	}
	f, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	wide, err := transform.ToWide(ctx, f, transform.WideSpec{Time: "t", Labels: []string{"label"}, Values: []string{"v"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = transform.GroupBy(ctx, wide, nil, []transform.Agg{transform.Sum(wide.Schema()[1].Name, "s")})
	if err == nil {
		t.Fatal("overflow not reported")
	}
	if strings.Contains(err.Error(), email) {
		t.Fatalf("error quotes the PII label: %v", err)
	}
}

// A rename onto another field's name does not quote a PII-derived name.
func TestRenameCollisionHidesPIIName(t *testing.T) {
	const email = "pii-user@example.com"
	b, err := frame.NewBuilder([]frame.FieldDef{
		{Name: "t", Type: frame.NonNull(frame.Time), Meta: frame.FieldMeta{Role: frame.RoleTime}},
		{Name: "label", Type: frame.NonNull(frame.String), Meta: frame.FieldMeta{Role: frame.RoleDimension, Classification: frame.ClassPII}},
		{Name: "v", Type: frame.NonNull(frame.Int64), Meta: frame.FieldMeta{Role: frame.RoleMetric}},
	})
	if err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, v := range []int64{math.MaxInt64, 1} {
		if err := b.AppendRow(when.Add(time.Duration(i)*time.Second), email, v); err != nil {
			t.Fatal(err)
		}
	}
	f, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	wide, err := transform.ToWide(ctx, f, transform.WideSpec{Time: "t", Labels: []string{"label"}, Values: []string{"v"}})
	if err != nil {
		t.Fatal(err)
	}
	renamed, err := transform.Rename(ctx, wide, map[string]string{wide.Schema()[1].Name: wide.Schema()[0].Name})
	if err == nil {
		t.Fatalf("collision not reported: %v", renamed.Schema())
	}
	if strings.Contains(err.Error(), email) {
		t.Fatalf("error quotes the PII label: %v", err)
	}
}
