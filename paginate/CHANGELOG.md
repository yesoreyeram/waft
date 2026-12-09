# Changelog

## Unreleased

- Initial `paginate` module: `Collect` pages through an API with a `Fetch` function and a `Strategy`; the `Cursor`, `Offset`, `PageNumber` and `Link` (RFC 8288 `rel="next"`) strategies; `Limits` on pages, items, bytes and total time; stop reasons (`no_next`, `empty_page`, `repeated_cursor`, `max_*`, `canceled`, `error`) with `Partial` results; `faults` errors with the stable codes `paginate.invalid_config`, `paginate.fetch_failed`, `paginate.invalid_page`, `paginate.bad_link` and `paginate.cross_origin_link`; a next link must stay on the origin of the first request; fuzz tests for the Link header parser and the next-link origin check.
