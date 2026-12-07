# Changelog

All notable changes to this module are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the module uses [semantic versioning](https://semver.org/).

## [Unreleased]

### Added

- `Clock` interface with `RealClock` and a deterministic, concurrency-safe `FakeClock`; fired and stopped fake timers are released, not kept alive by the pending list.
- `CheckGoroutines` goroutine leak check.
- `cassette`: HTTP record and replay `http.RoundTripper` with header and trailer redaction, and a record-time size budget matching the cassette file limit. Cassettes keep the response protocol and `Uncompressed` (optional `proto`, `proto_major`, `proto_minor` and `uncompressed` fields; absent means HTTP/1.1), the status line with its reason phrase (`status`, rebuilt from the code for older cassettes), `transfer_encoding` and `close`. An empty method is treated as `GET`, and request contexts are honoured while reading bodies and replaying: a body cut short by cancellation is never recorded, and a replay cancelled while waiting leaves its interaction unused. Replay finds an interaction in constant time through a per-request queue, so long cassettes replay in linear time. A `MaxBodyBytes` of `math.MaxInt64` reads whole bodies. `Parse` rejects response metadata replay could not serve consistently: a protocol whose name and version disagree, a status line for another code, or an empty transfer coding.
- `golden`: golden file assertions; the test binary owns the `-update` flag and passes it with `golden.Update(*update)`, so the package has no global state. Files are accessed through `os.Root`, so symlinks cannot escape `testdata`, and a golden file larger than `golden.MaxFileBytes` (64 MiB) fails the assertion instead of being read whole.
- `cassette.Parse` checks request digests: a `body_sha256` must be 64 lowercase hex digits and match a non-empty request `body`, and an empty one is computed from the body, so replay never serves a response recorded for a different request body.
- `golden`: update mode refuses output over `MaxFileBytes` instead of writing a golden file that could never be compared, so it cannot replace a usable one.
- `cassette.Parse` checks headers and trailers: names must be HTTP tokens (and canonical for the response, as `Header.Get` looks up only canonical names) and values cannot hold CR, LF or NUL, so replay never serves headers no HTTP response could carry.
- `golden`: the difference report compares lines in place instead of splitting both files into strings, so a large, newline-heavy output costs no extra memory in proportion to its line count, and long lines are quoted only up to 200 bytes.
- `cassette`: header values may not hold any control character other than tab (as net/http requires), recording refuses an interaction that loading would reject, so a saved cassette always replays, and the docs no longer claim that recording omits request bodies: it writes them with their digest.
- `cassette`: recording runs every check `Parse` runs (status code, content length, protocol, headers, bodies, digest) on the interaction it is about to keep, and refuses header and trailer values, status lines, URLs and methods that are not valid UTF-8, which the JSON cassette would silently replace with U+FFFD. A saved cassette therefore always loads and replays exactly what was recorded.
- `cassette`: a request without a body fails with the context's error once its context is done, in both modes, as a request with a body does; record mode no longer forwards it. `Transport.CloseIdleConnections` forwards to the wrapped transport in record mode, so `http.Client.CloseIdleConnections` releases its connections and goroutines.
- `cassette`: `Parse` (and recording) rejects a status line holding a control character and a transfer coding that is not an HTTP token, which `http.Response.Write` would emit verbatim, injecting header lines.
- `cassette`: reading a recorded or replayed response body after `Close` fails, as it does with net/http, so a client that reads after closing fails in tests too.
- `cassette`: a replayed response always has a non-nil `Header`, as a real transport's does, so a caller can add headers to a response recorded without any.
- `cassette`: a replay cancelled while it waited for another replay reports the cancellation, not a mismatch, even if that other replay used its interaction.
- `cassette`: a recorded or replayed response body fails with the request context's error once the context is done, as a real transport's body does. `golden`: a name must be a clean, slash-separated relative path (no `.` or `..` elements, empty elements, trailing slash or backslash), so each golden file has exactly one name and `Path` always names the file the assertion reads.
- `cassette`: record mode forwards a rewindable body (`GetBody`) only when the caller's request had one, so net/http retries the same requests on a broken reused connection as it would without the recorder.
- `cassette`: `Parse` rejects cassettes that encoding/json would silently change: bytes that are not valid UTF-8 and `\u` escapes of unpaired UTF-16 surrogates, which it would decode as U+FFFD.
