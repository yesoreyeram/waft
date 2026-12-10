# `testkit/golden`

Compares test output with golden files kept under `testdata`, and rewrites them when asked. Use it when the expected output is large or easier to review as a file than as an inline string.

## When to use

- A test renders a report, a table or a generated document and you want the whole output checked.
- You want to update expected output on purpose, after reviewing the change in the diff.

## Example

```go
var update = flag.Bool("update", false, "rewrite golden files")

func TestRender(t *testing.T) {
	out := render(sampleData())
	golden.Assert(t, "render", []byte(out), golden.Update(*update))
}
```

Run `go test ./... -update` once to write `testdata/render.golden`, review the diff, then commit it. Later runs fail if the output changes.

## Learn more

- `go doc github.com/yesoreyeram/waft/testkit/golden`.
