# Changelog

All notable changes to this module are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the module uses [semantic versioning](https://semver.org/).

## [Unreleased]

### Added

- Initial release: `Filter` with typed predicates (`Eq`, `Ne`, `Lt`, `Le`, `Gt`, `Ge`, `In`, `Contains`, `HasPrefix`, `HasSuffix`, `IsNull`, `IsNotNull`, `And`, `Or`, `Not`) and SQL three-valued null logic; `Select`, `Rename`, `Cast`, `Sort` (stable, nulls last), `Limit` and `Dedupe`.
- `GroupBy` with `Count`, `CountOf`, `Sum`, `Avg`, `Min`, `Max` and `Percentile` (linear interpolation).
- `ToWide` and `ToLong` for time series.
- `Limits` (`MaxRows`, `MaxBytes`, `MaxGroups`, `MaxFields`) with secure defaults, context checks in every row loop, and results that keep the input's status, reasons and lineage.
- Error codes `transform.*`, listed by `Codes`; reasons `cast_null` and `null_time_skipped`.
- Fuzz tests for the string conversions of `Cast`, the row keys of `Dedupe` and `GroupBy`, and exact int/float comparison.
