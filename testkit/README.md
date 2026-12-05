# testkit

Shared test helpers so every Waft module tests the same way. Standard library only.

| Package | What it gives you |
| --- | --- |
| `testkit` | `Clock` with `RealClock` and a deterministic `FakeClock`; `CheckGoroutines` leak check |
| `testkit/cassette` | HTTP record and replay (`http.RoundTripper`) with credentials redacted |
| `testkit/golden` | Golden files under `testdata` with an `-update` flag |

## Clock

Code that retries, times out or caches takes a `testkit.Clock` (or a smaller interface it declares itself). Production passes `testkit.RealClock{}`; tests pass a `*testkit.FakeClock`, which moves only when the test calls `Advance` or `Set`. Timers fire in deadline order, ties in creation order. `WaitForTimers(ctx, n)` lets a test wait until the code under test has started to sleep before advancing.

```go
clock := testkit.NewFakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
go worker(ctx, clock)              // calls clock.Sleep(ctx, time.Minute)
_ = clock.WaitForTimers(ctx, 1)    // worker is now sleeping
clock.Advance(time.Minute)         // worker wakes up
```

## Goroutine leaks

```go
func TestServer(t *testing.T) {
	testkit.CheckGoroutines(t) // fails the test if goroutines started here are still running at the end
	...
}
```

Goroutines get up to two seconds to finish after the test. Do not combine with `t.Parallel()`.

## HTTP record and replay

```go
mode := cassette.Replay
if *record { // a -record flag defined by your test binary
	mode = cassette.Record
}
rt, err := cassette.New(cassette.Options{Path: "testdata/github.json", Mode: mode})
if err != nil {
	t.Fatal(err)
}
t.Cleanup(func() {
	if err := rt.Save(); err != nil { // no-op in replay mode
		t.Error(err)
	}
})
client := &http.Client{Transport: rt}
```

- Requests match on method, full URL and the SHA-256 of the body. Recording writes request and response bodies as they are, with each request body's SHA-256: keep secrets out of recorded requests (a digest does not hide a short or guessable body). A request body may be deleted from a cassette while its digest is kept. Each recorded interaction is served once, in recording order, so repeated identical requests (retries, polling) replay their recorded sequence.
- Cassettes are checked when loaded: header names must be HTTP tokens (canonical for responses), header values cannot hold control characters other than tab, and a request digest must match its body. Recording checks the same rules, so a saved cassette always loads.
- A request without an unused match fails with an error naming method, URL and body hash.
- The values of `Authorization`, `Proxy-Authorization`, `Cookie`, `Set-Cookie`, `X-Api-Key` and any names in `Options.RedactHeaders` are written as `[redacted]`.
- Bodies are bounded (`Options.MaxBodyBytes`, default 10 MiB) in both modes. Text bodies are stored as text, binary bodies as base64. The original `Content-Length` is kept, so HEAD responses replay faithfully.
- Response trailers are recorded and replayed, redacted like headers. So are the protocol (`Proto`, `ProtoMajor`, `ProtoMinor`) and `Uncompressed`; cassettes without them replay as HTTP/1.1, not uncompressed.
- An empty request method is recorded and matched as `GET`, as in `net/http`.
- A cancelled request context stops reading the request body and fails a replay without using up its interaction.
- `Save` replaces the file atomically and is safe to call concurrently. It refuses to write a cassette larger than replay reads (256 MiB). In record mode, a request whose interaction would push the cassette past that limit fails instead of being kept.

## Golden files

Define the flag in the test binary and pass it to `golden.Assert`:

```go
var update = flag.Bool("update", false, "rewrite golden files")

func TestRender(t *testing.T) {
	golden.Assert(t, "render/basic", render(), golden.Update(*update)) // testdata/render/basic.golden
}
```

`go test ./... -update` rewrites the files. The package has no global state and registers no flags. Files are read and written through an `os.Root` on `testdata`, so a symlink pointing outside `testdata` is an error.

## Non-goals

- Mocking frameworks or assertion libraries.
- Redacting secrets in URLs, query parameters or bodies of cassettes: keep them out of recorded tests, or use fake credentials.
- Fuzzy request matching (by header, by JSON structure) in replay.
- Leak checks for tests that run in parallel.
