# Changelog

All notable changes to this module are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the module uses
[semantic versioning](https://semver.org/).

## [Unreleased]

### Added

- `Redactor` built with `New` from explicit `Rules`: key rules, pattern rules
  with optional `Check` and `Prefilter`, and classification tags.
- `DefaultRules` for common secrets (bearer tokens, JWTs, API keys, PEM private
  keys, URL passwords, assignments) and personal data (email addresses, card
  numbers with a Luhn check).
- `String`, `Error`, `SensitiveKey`, `Attr`, `Header` and `URL`.
- `NewHandler`, a `slog.Handler` wrapper that redacts messages, attributes,
  nested groups and `slog.LogValuer` values. Errors and other `slog.KindAny`
  values reach the next handler only as their checked text, never as the
  original value. The zero `slog.Attr`, an omission marker, is passed through
  unchanged.
- `WithHashKey` for keyed HMAC-SHA256 masks and `WithClasses` to keep only
  some classes of rules.
- Idempotent redaction (linear in the number of existing masks): text wholly inside an existing mask is not redacted
  again, also by custom patterns.
