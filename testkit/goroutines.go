package testkit

import (
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	// leakWait bounds how long CheckGoroutines waits for goroutines that
	// are still shutting down when the test ends.
	leakWait = 2 * time.Second
	// maxStackBytes bounds the buffer used to dump goroutine stacks.
	maxStackBytes = 64 << 20
)

// CheckGoroutines fails t if goroutines started during the test are still
// running when the test ends. Call it at the top of a test:
//
//	func TestServer(t *testing.T) {
//		testkit.CheckGoroutines(t)
//		...
//	}
//
// It records the goroutines that exist now and, in a [testing.TB.Cleanup]
// function, compares them with the goroutines that exist at the end of the
// test. Goroutines that are still stopping get up to two seconds to exit
// before the test fails. Do not use it in tests that call t.Parallel, since
// goroutines from other tests would be reported.
func CheckGoroutines(t testing.TB) {
	t.Helper()
	checkGoroutines(t, leakWait)
}

func checkGoroutines(t testing.TB, wait time.Duration) {
	before := goroutines()
	t.Cleanup(func() {
		t.Helper()
		if leaked := waitForLeaks(before, wait); len(leaked) > 0 {
			t.Errorf("testkit: %d goroutine(s) leaked:\n\n%s", len(leaked), strings.Join(leaked, "\n\n"))
		}
	})
}

// waitForLeaks returns the stacks of goroutines that are not in before,
// retrying with a growing pause until none are left or wait has elapsed.
func waitForLeaks(before map[int]string, wait time.Duration) []string {
	deadline := time.Now().Add(wait)
	pause := time.Millisecond
	for {
		leaked := newGoroutines(before, goroutines())
		if len(leaked) == 0 || time.Now().After(deadline) {
			return leaked
		}
		time.Sleep(pause)
		pause = min(2*pause, 100*time.Millisecond)
	}
}

// newGoroutines returns, sorted by goroutine ID, the stacks in after whose
// ID is not in before and which are not ignored.
func newGoroutines(before, after map[int]string) []string {
	var ids []int
	for id, stack := range after {
		if _, ok := before[id]; ok || ignored(stack) {
			continue
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = after[id]
	}
	return out
}

// ignored reports whether stack belongs to a goroutine started lazily by
// the runtime or the testing package, which is not a leak of the code under
// test.
func ignored(stack string) bool {
	for _, s := range []string{
		"os/signal.signal_recv",
		"os/signal.loop",
		"runtime.ensureSigM",
		"testing.(*T).Run",
		"testing.runFuzzing",
		"testing.tRunner.func1",
	} {
		if strings.Contains(stack, s) {
			return true
		}
	}
	return false
}

// goroutines returns the stack of every goroutine, keyed by goroutine ID.
func goroutines() map[int]string {
	return parseGoroutines(allStacks())
}

// allStacks returns runtime.Stack for all goroutines, growing the buffer up
// to maxStackBytes.
func allStacks() string {
	buf := make([]byte, 64<<10)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) || len(buf) >= maxStackBytes {
			return string(buf[:n])
		}
		buf = make([]byte, min(2*len(buf), maxStackBytes))
	}
}

// parseGoroutines splits a runtime.Stack dump into goroutine blocks keyed by
// ID. Each block starts with a line like "goroutine 7 [running]:" and blocks
// are separated by a blank line. Blocks it cannot read are skipped.
func parseGoroutines(dump string) map[int]string {
	out := make(map[int]string)
	for block := range strings.SplitSeq(dump, "\n\n") {
		block = strings.TrimSpace(block)
		header, _, _ := strings.Cut(block, "\n")
		rest, ok := strings.CutPrefix(header, "goroutine ")
		if !ok {
			continue
		}
		idText, _, ok := strings.Cut(rest, " ")
		if !ok {
			continue
		}
		id, err := strconv.Atoi(idText)
		if err != nil {
			continue
		}
		out[id] = block
	}
	return out
}
