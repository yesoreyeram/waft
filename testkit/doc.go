// Package testkit holds shared test helpers so every Waft module tests the
// same way. It depends only on the standard library.
//
// This package provides:
//
//   - [Clock], with [RealClock] for production and [FakeClock] for tests of
//     retries, timeouts and caches. A FakeClock moves only when the test
//     advances it and fires timers in a fixed order.
//   - [CheckGoroutines], which fails a test that leaves goroutines running.
//
// Subpackages provide:
//
//   - [github.com/yesoreyeram/waft/testkit/cassette]: HTTP record and replay
//     with credentials redacted.
//   - [github.com/yesoreyeram/waft/testkit/golden]: golden files with an
//     -update flag.
package testkit
