# Changelog

All notable changes to this module are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the module uses [semantic versioning](https://semver.org/).

## [Unreleased]

### Added

- Initial release: `Error` with code, category, public message, internal detail, cause and attributes.
- `CategoryOf`, `CodeOf`, `IsRetryable`, `PublicMessage`, `HTTPStatus` and `As`, working through wrapped errors.
- Code format and `ValidateCode`.
- RFC 9457 `Problem` and `NewProblem`.
- `slog.LogValuer` implementation.
