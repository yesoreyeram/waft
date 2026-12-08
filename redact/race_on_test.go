//go:build race

package redact

// raceEnabled reports whether the tests run under the race detector, which
// makes the work of the largest inputs some ten times slower: tests scale
// those down with it, and the job without the detector runs them in full.
const raceEnabled = true
