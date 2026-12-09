//go:build !race

package redact

// raceEnabled reports whether the tests run under the race detector (see
// race_on_test.go).
const raceEnabled = false
