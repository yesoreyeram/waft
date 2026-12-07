package cassette_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"

	"github.com/yesoreyeram/waft/testkit/cassette"
)

func Example() {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"login":"octocat"}`)
	}))
	dir, _ := os.MkdirTemp("", "cassette")
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "user.json")

	get := func(rt http.RoundTripper) string {
		client := &http.Client{Transport: rt}
		req, _ := http.NewRequest("GET", api.URL+"/user", nil)
		req.Header.Set("Authorization", "Bearer not-for-the-cassette")
		resp, err := client.Do(req)
		if err != nil {
			return "error: " + err.Error()
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}

	// Record once against the real server.
	rec, _ := cassette.New(cassette.Options{Path: path, Mode: cassette.Record})
	fmt.Println("recorded:", get(rec))
	if err := rec.Save(); err != nil {
		fmt.Println(err)
	}
	api.Close()

	// Replay without the network.
	play, _ := cassette.New(cassette.Options{Path: path, Mode: cassette.Replay})
	fmt.Println("replayed:", get(play))

	data, _ := os.ReadFile(path)
	fmt.Println("token in cassette:", strings.Contains(string(data), "not-for-the-cassette"))
	// Output:
	// recorded: {"login":"octocat"}
	// replayed: {"login":"octocat"}
	// token in cassette: false
}
