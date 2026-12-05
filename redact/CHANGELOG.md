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
  original value. The zero `slog.Attr` and empty groups, which handlers omit,
  are passed through unchanged, even under a sensitive key.
- `WithHashKey` for keyed HMAC-SHA256 masks and `WithClasses` to keep only
  some classes of rules.
- Idempotent redaction (linear in the number of existing masks): text wholly
  inside an existing mask, or a run of adjacent masks, is not redacted again,
  also by custom patterns, and a match is never allowed to cut a mask in two.
- `URL` fails closed: a query or fragment parameter whose key or value is not
  validly percent-encoded is masked (the whole parameter if the key is
  malformed). Fragment parameters are decoded as paths, keeping `+`. Userinfo
  passwords are masked whenever `ClassSecret` rules are enabled, otherwise
  only if they contain a pattern match.
  A query or fragment parameter whose decoded key, or whose decoded
  `key=value` text as a whole, holds a pattern match is masked entirely, so a
  token split at a padding `=` (`#Bearer%20abcdefgh==`) is caught.
- The `url-credentials` pattern accepts complete masks in the user name, so
  `postgres://[redacted]:hunter2@db/x` (also with a hashed mask) still has its
  password masked.
- Calls into code outside the package (`Error`, `String`, `Format` and
  `LogValue` methods) are guarded in `Error`, `Attr` and `Handler`: a method
  that panics, as one may for a typed nil pointer, yields the mask, with no
  panic message or stack trace.
