# Changelog

All notable changes to this module are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the module uses [semantic versioning](https://semver.org/).

## [Unreleased]

### Added

- `Clock` interface with `RealClock` and a deterministic, concurrency-safe `FakeClock`.
- `CheckGoroutines` goroutine leak check.
- `cassette`: HTTP record and replay `http.RoundTripper` with header and trailer redaction, and a record-time size budget matching the cassette file limit.
- `golden`: golden file assertions with an `-update` flag bound by the test binary; files are accessed through `os.Root`, so symlinks cannot escape `testdata`.
