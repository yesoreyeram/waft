# `testkit/cassette`

Records real HTTP interactions to a JSON file (a cassette) and replays them in later test runs. Tests of HTTP clients become fast, deterministic and work offline.

## When to use

- You test a client against a real API once, and then want every later test run to use the recording.
- You want tests that never touch the network.

## Example

```go
tr, err := cassette.New(cassette.Options{
	Path: "testdata/github-user.json",
	Mode: cassette.Replay, // use cassette.Record once to create the file
	RedactHeaders: []string{"X-Api-Key"}, // custom credential headers
})
if err != nil {
	t.Fatal(err)
}
client := &http.Client{Transport: tr}
resp, err := client.Get("https://api.github.com/user")
```

The values of `Authorization` and other default credential headers are replaced with `[redacted]`. Add your own credential headers to `RedactHeaders`. Be aware that the **full request URL and both bodies are written to the file unredacted**: a token in a query string or a response body ends up in the cassette. Review cassettes before you commit them. In record mode, call `tr.Save()` to write the file.

## Learn more

- `go doc github.com/yesoreyeram/waft/testkit/cassette`.
