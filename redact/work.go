package redact

import "sync/atomic"

// workMeter, when a test sets it, counts the package's own work in steps
// that do not depend on the machine or its load: bytes read by a rule's
// searches and prefilters, bytes compared when sorting map keys and
// header names, bytes scanned for a recovered panic, and each step of
// the walks that find the cost of a map key. Tests assert bounds on it,
// and on how it grows with the input, instead of on elapsed time. It is
// nil outside those tests, and set only by tests that do not run in
// parallel, so it never changes while another goroutine reads it.
var workMeter *atomic.Int64

// meter adds n steps of work to [workMeter], if it is set.
func meter(n int) {
	if m := workMeter; m != nil {
		m.Add(int64(n))
	}
}
