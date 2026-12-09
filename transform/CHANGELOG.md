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

### Fixed (first review)

- `DefaultLimits` is a function returning a new value, not a mutable package variable.
- `Limit`, `Sort` without keys, `Select`, `Rename`, `Dedupe` and `Cast` never allocate or visit more than one row past `MaxRows`, so frames without fields claiming `math.MaxInt` rows no longer panic, and `MaxRows: math.MaxInt` no longer overflows in `Cast`.
- `ToWide` fields take the most sensitive classification of their value field and labels, since their names hold label values; `ToLong` gives its series field the classification of the value fields.
- `Cast` of a time to string writes offsets RFC 3339 cannot express (seconds, beyond ±24 hours) in UTC, so the instant survives a round trip.
- `GroupBy` checks the context after computing aggregates, so a cancellation while percentiles sort is not reported as success.
- `Avg` no longer overflows for large finite values (`[1e308, 1e308]`), and `Percentile` interpolates endpoints of opposite signs with weights (`[-1e308, 1e308]`); Inf and NaN behave as before. New fuzz target `FuzzAvgPercentile`.
- `ToLong` requires a `time` field, like `ToWide`, and checks the context per output row.
