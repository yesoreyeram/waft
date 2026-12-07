package testkit

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// recorder is a testing.TB that records failures and cleanups instead of
// failing the real test.
type recorder struct {
	testing.TB
	errors   []string
	cleanups []func()
}

func (r *recorder) Helper()          {}
func (r *recorder) Cleanup(f func()) { r.cleanups = append(r.cleanups, f) }
func (r *recorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *recorder) finish() {
	for i := len(r.cleanups) - 1; i >= 0; i-- {
		r.cleanups[i]()
	}
}

func TestCheckGoroutinesPasses(t *testing.T) {
	CheckGoroutines(t)
	done := make(chan struct{})
	go func() { <-done }()
	close(done) // the goroutine exits shortly after; the retry absorbs it
}

func TestCheckGoroutinesCleanupReports(t *testing.T) {
	r := &recorder{TB: t}
	checkGoroutines(r, 50*time.Millisecond)
	stop := make(chan struct{})
	go leakyWorker(stop)
	start := time.Now()
	r.finish()
	if time.Since(start) < 50*time.Millisecond {
		t.Error("leak reported before the wait elapsed")
	}
	close(stop)
	if len(r.errors) != 1 || !strings.Contains(r.errors[0], "1 goroutine(s) leaked") || !strings.Contains(r.errors[0], "leakyWorker") {
		t.Fatalf("errors = %q, want one leak report naming leakyWorker", r.errors)
	}
}

func leakyWorker(stop chan struct{}) { <-stop }

func TestParseGoroutines(t *testing.T) {
	tests := []struct {
		name string
		dump string
		want []int
	}{
		{name: "empty", dump: "", want: nil},
		{name: "one", dump: "goroutine 1 [running]:\nmain.main()\n", want: []int{1}},
		{name: "two", dump: "goroutine 1 [running]:\nmain.main()\n\ngoroutine 22 [chan receive]:\nmain.f()\n", want: []int{1, 22}},
		{name: "junk skipped", dump: "hello\n\ngoroutine x [running]:\n\ngoroutine\n\ngoroutine 5 [select]:\nf()", want: []int{5}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseGoroutines(tt.dump)
			if len(got) != len(tt.want) {
				t.Fatalf("got %d goroutines, want %d: %v", len(got), len(tt.want), got)
			}
			for _, id := range tt.want {
				if !strings.HasPrefix(got[id], fmt.Sprintf("goroutine %d ", id)) {
					t.Errorf("goroutine %d: block %q", id, got[id])
				}
			}
		})
	}
}

func TestNewGoroutinesIgnoresRuntimeHelpers(t *testing.T) {
	before := map[int]string{1: "goroutine 1 [running]:\nmain.main()"}
	after := map[int]string{
		1: before[1],
		3: "goroutine 3 [chan receive]:\nexample.leak()",
		2: "goroutine 2 [select]:\nos/signal.signal_recv()",
		4: "goroutine 4 [chan receive]:\nexample.other()",
	}
	got := newGoroutines(before, after)
	if len(got) != 2 || !strings.Contains(got[0], "leak") || !strings.Contains(got[1], "other") {
		t.Errorf("newGoroutines = %q", got)
	}
}

func FuzzParseGoroutines(f *testing.F) {
	f.Add("goroutine 1 [running]:\nmain.main()\n\ngoroutine 2 [select]:\nf()")
	f.Add(allStacks())
	f.Fuzz(func(t *testing.T, dump string) {
		for id, block := range parseGoroutines(dump) {
			if !strings.HasPrefix(block, "goroutine ") {
				t.Fatalf("block for %d does not start with a header: %q", id, block)
			}
		}
	})
}
