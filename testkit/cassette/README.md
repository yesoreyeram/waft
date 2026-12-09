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
})
if err != nil {
	t.Fatal(err)
}
client := &http.Client{Transport: tr}
resp, err := client.Get("https://api.github.com/user")
```

Credentials never reach the cassette: the values of `Authorization` and similar headers are replaced with `[redacted]`. In record mode, call `tr.Save()` to write the file.

## Learn more

- `go doc github.com/yesoreyeram/waft/testkit/cassette`.
