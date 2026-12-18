# `extract/jsonata`

JSONata extractor: a JSONata expression selects or reshapes records from a JSON payload, and the result becomes a frame. Layer 2 (data access and processing). Tracked in [#27](https://github.com/yesoreyeram/waft/issues/27); the library choice is in [ADR 0004](../../docs/adr/0004-jsonata-library.md).

## When to use

- A manifest source needs filtering, projection or reshaping before the columns are read, for example `orders[status = "paid"]`.
- The payload is nested and the columns are not top-level keys. The `extract` JSON columns read top-level keys only.

Use `extract` alone when the records are already top-level JSON objects or NDJSON lines.

## Example

```go
x, err := jsonata.New(`orders[status = "paid"].{"id": id, "total": total}`, extract.Spec{
    Name: "paid_orders",
    Columns: []extract.Column{
        {Name: "id", Type: frame.Int64},
        {Name: "total", Type: frame.Float64},
    },
}, jsonata.Options{})
if err != nil {
    return err
}
f, err := x.Extract(ctx, body) // body is an io.Reader
```

The expression must return an object (one record), an array of objects (one record each) or nothing (no records). A scalar or a list of scalars is an error. Columns read the top-level keys of those records, and typing, Strict and Lenient modes and frame limits work as in [`extract`](../README.md).

## Options

- `Timeout` bounds one evaluation, including the wait for the evaluation slot. Zero means 5 s.
- `Limits.MaxBytes` and `Limits.MaxDepth` bound the payload. Exceeding them is an error here, not a truncated frame, because JSONata cannot run on part of a document.
- Record limits (`MaxRows`, `MaxColumns`, `MaxLineBytes`, `MaxFrameBytes`) apply to the result, as in `extract`.

## Errors

| Code | Meaning |
|------|---------|
| `jsonata.expression_invalid` | The expression does not compile. |
| `jsonata.evaluation_failed` | The expression failed on this payload. |
| `jsonata.timeout` | Evaluation did not finish within `Timeout`. |
| `jsonata.limit_exceeded` | The payload is over `MaxBytes` or `MaxDepth`. |
| `jsonata.result_invalid` | The result is not objects. |

Errors from the record stage use the `extract` codes (`extract.syntax`, `extract.value_invalid`, `extract.spec_invalid`, `extract.read_failed`).

## Known limits

- **One evaluation at a time per process.** The library (`github.com/blues/jsonata-go` v1.5.4) writes shared state during evaluation, so parallel evaluation is a data race. Extraction is serialized, and the timeout covers the wait.
- **Runaway expressions hold the slot.** A timeout frees the caller, not the evaluation. The expression keeps the slot and its CPU until it returns, so one runaway delays every JSONata extraction in the process. Run untrusted expressions under a CPU limit.
- **Conformance is jsonata-js 1.5.4.** Newer JSONata features are not implemented by the library. Check the expression against the library before a manifest depends on it.
- **The library holds the result in memory.** Its output is not bounded while it is built. The result is encoded record by record with a check against `MaxBytes` and the context, so an oversized result fails early after evaluation.
- **Errors do not quote the expression or the payload.** Only the code and a fixed message are returned, so logs do not leak either.
- **Numbers are float64.** Integers above 2^53 lose precision.
- **Inferred columns are in name order.** Records are re-encoded with sorted keys.
