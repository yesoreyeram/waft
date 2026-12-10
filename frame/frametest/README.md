# `frame/frametest`

Assertions for tests that produce frames. `Equal` fails the test with a readable diff when two frames differ; `Diff` returns that difference as an error, for code that is not itself a test.

## When to use

- A test compares the frame an operation returned with the frame it expects.
- You want a failure message that shows which field or row differs.

## Example

```go
func TestGroupByRegion(t *testing.T) {
	got := run(t)
	want := buildExpected(t)
	frametest.Equal(t, got, want)
}
```

## Learn more

- `go doc github.com/yesoreyeram/waft/frame/frametest`.
