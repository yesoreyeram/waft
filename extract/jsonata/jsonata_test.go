package jsonata

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	bj "github.com/blues/jsonata-go"

	"github.com/yesoreyeram/waft/extract"
	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/frame"
)

const items = `{"items":[{"id":1,"name":"a","score":3},{"id":2,"name":"b","score":1},{"id":3,"name":"c","score":5}]}`

func cols() []extract.Column {
	return []extract.Column{
		{Name: "id", Type: frame.Int64},
		{Name: "name", Type: frame.String},
		{Name: "score", Type: frame.Int64},
	}
}

func run(t *testing.T, expr, payload string, spec extract.Spec, opts Options) (*frame.Frame, error) {
	t.Helper()
	x, err := New(expr, spec, opts)
	if err != nil {
		return nil, err
	}
	return x.Extract(context.Background(), strings.NewReader(payload))
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("want %s, got no error", code)
	}
	if got := faults.CodeOf(err); got != code {
		t.Fatalf("code = %q, want %q (%v)", got, code, err)
	}
}

func TestSelectAndReshape(t *testing.T) {
	spec := extract.Spec{Name: "t", Columns: cols()}
	f, err := run(t, `items[score > 2]`, items, spec, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if f.Len() != 2 {
		t.Fatalf("rows = %d, want 2", f.Len())
	}
	if f.Status() != frame.StatusComplete {
		t.Fatalf("status = %v, want complete", f.Status())
	}
}

func TestProjectionRenamesKeys(t *testing.T) {
	spec := extract.Spec{Name: "t", Columns: []extract.Column{{Name: "label", Type: frame.String}}}
	f, err := run(t, `items.{"label": name}`, items, spec, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if f.Len() != 3 {
		t.Fatalf("rows = %d, want 3", f.Len())
	}
}

func TestSingleObjectIsOneRecord(t *testing.T) {
	spec := extract.Spec{Name: "t", Columns: []extract.Column{{Name: "id", Type: frame.Int64}}}
	f, err := run(t, `items[0]`, items, spec, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if f.Len() != 1 {
		t.Fatalf("rows = %d, want 1", f.Len())
	}
}

func TestUndefinedIsNoRecords(t *testing.T) {
	spec := extract.Spec{Name: "t", Columns: cols()}
	f, err := run(t, `items[score > 100]`, items, spec, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if f.Len() != 0 {
		t.Fatalf("rows = %d, want 0", f.Len())
	}
}

func TestScalarResultIsRejected(t *testing.T) {
	spec := extract.Spec{Name: "t"}
	_, err := run(t, `items.id`, items, spec, Options{})
	wantCode(t, err, CodeResultInvalid)
}

func TestCompileErrorIsRejected(t *testing.T) {
	_, err := New(`items[`, extract.Spec{Name: "t"}, Options{})
	wantCode(t, err, CodeExpressionInvalid)
}

func TestInvalidSpecIsRejected(t *testing.T) {
	_, err := New(`items`, extract.Spec{Name: "t", Limits: extract.Limits{MaxRows: -1}}, Options{})
	wantCode(t, err, extract.CodeSpecInvalid)
	_, err = New(`items`, extract.Spec{Name: "t"}, Options{Timeout: -time.Second})
	wantCode(t, err, extract.CodeSpecInvalid)
}

func TestStrictValueMismatchComesFromRecordStage(t *testing.T) {
	spec := extract.Spec{Name: "t", Columns: []extract.Column{{Name: "name", Type: frame.Int64}}}
	_, err := run(t, `items`, items, spec, Options{})
	wantCode(t, err, extract.CodeValueInvalid)
}

func TestMalformedPayload(t *testing.T) {
	spec := extract.Spec{Name: "t"}
	_, err := run(t, `items`, `{"items":[`, spec, Options{})
	wantCode(t, err, extract.CodeSyntax)
	_, err = run(t, `items`, `{} {}`, spec, Options{})
	wantCode(t, err, extract.CodeSyntax)
}

func TestPayloadOverMaxBytes(t *testing.T) {
	spec := extract.Spec{Name: "t", Limits: extract.Limits{MaxBytes: 8}}
	_, err := run(t, `items`, items, spec, Options{})
	wantCode(t, err, CodeLimitExceeded)
}

func TestPayloadOverMaxDepth(t *testing.T) {
	spec := extract.Spec{Name: "t", Limits: extract.Limits{MaxDepth: 2}}
	_, err := run(t, `$`, `[[[1]]]`, spec, Options{})
	wantCode(t, err, CodeLimitExceeded)
}

func TestTimeoutAbandonsEvaluation(t *testing.T) {
	// A long reduction; a nanosecond timeout always fires first.
	spec := extract.Spec{Name: "t"}
	_, err := run(t, `$sum([1..1000000])`, `{}`, spec, Options{Timeout: time.Nanosecond})
	wantCode(t, err, CodeTimeout)
}

func TestContextCancellation(t *testing.T) {
	x, err := New(`items`, extract.Spec{Name: "t"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := x.Extract(ctx, strings.NewReader(items)); err == nil {
		t.Fatal("want an error from a cancelled context")
	}
}

// TestConcurrentUse runs one extractor from many goroutines; run with -race.
// Evaluations are serialized, so the timeout covers the queue as well: it is
// long here so that queued callers do not time out.
func TestConcurrentUse(t *testing.T) {
	x, err := New(`items[score > 2]`, extract.Spec{Name: "t", Columns: cols()}, Options{Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f, err := x.Extract(context.Background(), strings.NewReader(items))
			if err != nil || f.Len() != 2 {
				t.Errorf("rows = %v, err = %v", f, err)
			}
		}()
	}
	wg.Wait()
}

// TestConformance pins the JSONata features this package relies on, as
// implemented by jsonata-js 1.5.4 (see the package's Known limits).
func TestConformance(t *testing.T) {
	var doc any
	if err := json.Unmarshal([]byte(items), &doc); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		expr string
		want any
	}{
		{`$count(items)`, 3.0},
		{`$string(items[0].id)`, "1"},
		{`items[name in ["a","c"]].id`, []any{1.0, 3.0}},
		{`$sum(items.score)`, 9.0},
		{`$sum(items[score > 2].score)`, 8.0},
	}
	for _, c := range cases {
		expr, err := bj.Compile(c.expr)
		if err != nil {
			t.Fatalf("%s: compile: %v", c.expr, err)
		}
		got, err := expr.Eval(doc)
		if err != nil {
			t.Fatalf("%s: eval: %v", c.expr, err)
		}
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(c.want)
		if string(gb) != string(wb) {
			t.Fatalf("%s = %s, want %s", c.expr, gb, wb)
		}
	}
}

func TestInvalidUTF8IsRejected(t *testing.T) {
	_, err := run(t, `items`, "{\"items\":[\"\xff\"]}", extract.Spec{Name: "t"}, Options{})
	wantCode(t, err, extract.CodeSyntax)
}

func TestUnpairedSurrogateIsRejected(t *testing.T) {
	for _, p := range []string{
		`{"items":["\ud800"]}`,
		`{"items":["\udc00"]}`,
		`{"items":["\ud800A"]}`,
	} {
		_, err := run(t, `items`, p, extract.Spec{Name: "t"}, Options{})
		wantCode(t, err, extract.CodeSyntax)
	}
}

func TestPairedSurrogateAndEscapedBackslashAreAccepted(t *testing.T) {
	for _, p := range []string{
		`{"items":[{"v":"😀"}]}`,
		`{"items":[{"v":"\\ud800"}]}`,
	} {
		if _, err := run(t, `items`, p, extract.Spec{Name: "t"}, Options{}); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
}

func TestCancelledContextStopsRead(t *testing.T) {
	x, err := New(`items`, extract.Spec{Name: "t"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = x.Extract(ctx, strings.NewReader(items))
	if err != context.Canceled {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestResultOverMaxBytesIsRejected(t *testing.T) {
	spec := extract.Spec{Name: "t", Limits: extract.Limits{MaxBytes: 4096}}
	// The payload fits; the result (a copy of every record) does not.
	payload := `{"items":[` + strings.Repeat(`{"v":"x"},`, 400) + `{"v":"x"}]}`
	_, err := run(t, `items.{"v": v, "w": v}`, payload, spec, Options{})
	wantCode(t, err, CodeLimitExceeded)
}

func TestErrorsDoNotQuoteExpressionOrPayload(t *testing.T) {
	_, err := New(`secretToken[`, extract.Spec{Name: "t"}, Options{})
	if err == nil || strings.Contains(err.Error(), "secretToken") {
		t.Fatalf("compile error leaks the expression: %v", err)
	}
	_, err = run(t, `items.nope.(`, `{"items":[]}`, extract.Spec{Name: "t"}, Options{})
	if err == nil {
		t.Fatal("want an error")
	}
	_, err = run(t, `$assert(false, "payload-marker")`, `{"marker":"payload-marker"}`, extract.Spec{Name: "t"}, Options{})
	if err == nil || strings.Contains(err.Error(), "payload-marker") {
		t.Fatalf("evaluation error leaks the payload: %v", err)
	}
	_, err = run(t, `items`, `{"items":[{"marker":"payload-marker"}`, extract.Spec{Name: "t"}, Options{})
	if err == nil || strings.Contains(err.Error(), "payload-marker") {
		t.Fatalf("decode error leaks the payload: %v", err)
	}
}

func TestMaxBytesAtInt64DoesNotOverflow(t *testing.T) {
	spec := extract.Spec{Name: "t", Limits: extract.Limits{MaxBytes: math.MaxInt64}}
	if _, err := run(t, `items`, `{"items":[]}`, spec, Options{}); err != nil {
		t.Fatalf("valid payload rejected: %v", err)
	}
}

func TestCallerColumnsAreCopied(t *testing.T) {
	cols := []extract.Column{{Name: "id", Type: frame.Int64}}
	x, err := New(`items`, extract.Spec{Name: "t", Columns: cols}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	cols[0].Name = "changed"
	f, err := x.Extract(context.Background(), strings.NewReader(items))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Field("id"); !ok {
		t.Fatal("column changed by the caller after New")
	}
}

// The encoder's output matches encoding/json for the values a result can
// hold: escaped strings, typed collections and nested objects.
func TestEncoderMatchesJSONMarshal(t *testing.T) {
	tricky := "a\"b\\c\n\r\t\x01<>&\u2028\u2029\xff😀"
	v := []any{
		map[string]any{
			"b": 1.5,
			"a": []any{"x", true, nil},
			"c": map[string]any{"z": tricky},
			"d": map[string]int{"k": 3, "j": 2},
			"e": []string{"p", "q"},
			"f": (*int)(nil),
			"g": []int(nil),
		},
		map[string]any{},
		map[string]any{"s": []map[string]any{{"x": 1}}},
	}
	got, err := recordLines(context.Background(), v, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	want := ""
	for _, it := range v {
		b, err := json.Marshal(it)
		if err != nil {
			t.Fatal(err)
		}
		want += string(b) + "\n"
	}
	if string(got) != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

// A string is refused before any of it is written when it cannot fit.
func TestEncoderBoundsStrings(t *testing.T) {
	big := strings.Repeat("<", 100000)
	_, err := recordLines(context.Background(), []any{map[string]any{"s": big}}, 1000)
	wantCode(t, err, CodeLimitExceeded)
}

// A cyclic value is refused instead of recursing until the limit.
func TestEncoderRefusesCycles(t *testing.T) {
	m := map[string]any{}
	m["self"] = m
	_, err := recordLines(context.Background(), []any{m}, 1<<30)
	wantCode(t, err, CodeResultInvalid)
}

func TestReaderErrorTextIsNotKept(t *testing.T) {
	x, err := New(`items`, extract.Spec{Name: "t"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = x.Extract(context.Background(), failingReader{})
	if err == nil || strings.Contains(err.Error(), "payload-marker") {
		t.Fatalf("reader error text leaked: %v", err)
	}
	if faults.CodeOf(err) != extract.CodeReadFailed {
		t.Fatalf("code = %q", faults.CodeOf(err))
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("payload-marker") }

func TestTypedSliceResultIsRecords(t *testing.T) {
	// $match returns []map[string]any, not []any; each map is a record.
	v := []map[string]any{{"x": 1}, {"x": 2}}
	items := topLevelItems(v)
	if len(items) != 2 {
		t.Fatalf("items = %d, want 2", len(items))
	}
	got, err := recordLines(context.Background(), v, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if want := "{\"x\":1}\n{\"x\":2}\n"; string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestCancelStopsLongString(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	long := strings.Repeat("a", 1<<20)
	e := &encoder{ctx: ctx, limit: 1 << 30}
	if err := e.str(long); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
