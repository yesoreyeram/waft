package cassette

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// server echoes the method and body and sets a cookie.
func server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Set-Cookie", "session=s3cr3t")
		w.Header().Set("X-Request-Id", "abc")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, r.Method+":"+string(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func do(t *testing.T, rt http.RoundTripper, method, url, body string, header http.Header) (*http.Response, string, error) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(b), nil
}

func TestRecordThenReplay(t *testing.T) {
	srv := server(t)
	path := filepath.Join(t.TempDir(), "sub", "cassette.json")
	secrets := http.Header{
		"Authorization":   {"Bearer tok3n"},
		"Cookie":          {"a=s3cr3t"},
		"X-Api-Key":       {"k3y"},
		"X-Custom-Secret": {"cust0m"},
		"Accept":          {"application/json"},
	}

	rec, err := New(Options{Path: path, Mode: Record, RedactHeaders: []string{"x-custom-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	requests := []struct{ method, body string }{
		{"GET", ""},
		{"POST", `{"a":1}`},
		{"POST", `{"a":2}`},
		{"POST", "\xff\xfe binary"},
	}
	for _, r := range requests {
		resp, body, err := do(t, rec, r.method, srv.URL+"/items?q=1", r.body, secrets)
		if err != nil {
			t.Fatalf("record %s: %v", r.method, err)
		}
		if body != r.method+":"+r.body || resp.StatusCode != http.StatusCreated {
			t.Fatalf("record %s: got %d %q", r.method, resp.StatusCode, body)
		}
	}
	if err := rec.Save(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"tok3n", "s3cr3t", "k3y", "cust0m"} {
		if bytes.Contains(data, []byte(secret)) {
			t.Errorf("cassette contains secret %q", secret)
		}
	}
	if !bytes.Contains(data, []byte(Redacted)) || !bytes.Contains(data, []byte("application/json")) {
		t.Errorf("cassette lacks redacted or plain headers:\n%s", data)
	}

	srv.Close() // replay must not need the network
	play, err := New(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	// Replay in a different order: matching uses method, URL and body.
	for _, i := range []int{3, 1, 0, 2} {
		r := requests[i]
		resp, body, err := do(t, play, r.method, srv.URL+"/items?q=1", r.body, nil)
		if err != nil {
			t.Fatalf("replay %d: %v", i, err)
		}
		if body != r.method+":"+r.body || resp.StatusCode != http.StatusCreated || resp.Header.Get("X-Request-Id") != "abc" {
			t.Errorf("replay %d: got %d %q %v", i, resp.StatusCode, body, resp.Header)
		}
		if got := resp.Header.Get("Set-Cookie"); got != Redacted {
			t.Errorf("replay %d: Set-Cookie = %q", i, got)
		}
	}
	// Every interaction is used once.
	_, _, err = do(t, play, "GET", srv.URL+"/items?q=1", "", nil)
	if err == nil || !strings.Contains(err.Error(), "no unused interaction") {
		t.Errorf("second replay of GET: err = %v", err)
	}
	if err := play.Save(); err != nil {
		t.Errorf("Save in replay mode = %v", err)
	}
}

func TestReplayMismatch(t *testing.T) {
	path := writeCassette(t, `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x/a","body_sha256":"`+hash(nil)+`"},"response":{"status_code":200,"body":"ok"}}]}`)
	play, err := New(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct{ name, method, url, body string }{
		{"method", "POST", "http://x/a", ""},
		{"url", "GET", "http://x/b", ""},
		{"body", "GET", "http://x/a", "x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := do(t, play, tt.method, tt.url, tt.body, nil)
			if err == nil || !strings.Contains(err.Error(), tt.method+" "+tt.url) {
				t.Errorf("err = %v", err)
			}
		})
	}
	_, body, err := do(t, play, "GET", "http://x/a", "", nil)
	if err != nil || body != "ok" {
		t.Errorf("matching request: %q, %v", body, err)
	}
}

func TestNewErrors(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name string
		opts Options
		want string
	}{
		{"no path", Options{}, "path is required"},
		{"missing file", Options{Path: filepath.Join(dir, "nope.json")}, "no such file"},
		{"bad json", Options{Path: writeCassette(t, "{")}, "decode"},
		{"bad mode", Options{Path: "x", Mode: Mode(9)}, "unknown mode"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(tt.opts)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestParse(t *testing.T) {
	ok := `{"request":{"method":"GET","url":"http://x","body_sha256":""},"response":{"status_code":200}}`
	tests := []struct {
		name, data, want string
	}{
		{"valid", `{"version":1,"interactions":[` + ok + `]}`, ""},
		{"empty", `{"version":1,"interactions":[]}`, ""},
		{"version", `{"version":2}`, "unsupported version"},
		{"unknown field", `{"version":1,"extra":true}`, "unknown field"},
		{"trailing", `{"version":1} {}`, "unexpected data"},
		{"no method", `{"version":1,"interactions":[{"request":{"url":"http://x"},"response":{"status_code":200}}]}`, "method and url"},
		{"status", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":42}}]}`, "invalid status"},
		{"encoding", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x","body_encoding":"rot13"},"response":{"status_code":200}}]}`, "unknown body encoding"},
		{"base64", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":200,"body":"!!","body_encoding":"base64"}}]}`, "invalid base64"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.data))
			if tt.want == "" {
				if err != nil {
					t.Errorf("Parse = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Parse = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestBodyLimits(t *testing.T) {
	srv := server(t)
	rec, err := New(Options{Path: filepath.Join(t.TempDir(), "c.json"), Mode: Record, MaxBodyBytes: 4})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := do(t, rec, "POST", srv.URL, "too long", nil); err == nil || !strings.Contains(err.Error(), "request body") {
		t.Errorf("large request: err = %v", err)
	}
	// The response "GET:" is 4 bytes; "POST:ab" is 7.
	if _, _, err := do(t, rec, "GET", srv.URL, "", nil); err != nil {
		t.Errorf("small response: %v", err)
	}
	if _, _, err := do(t, rec, "POST", srv.URL, "ab", nil); err == nil || !strings.Contains(err.Error(), "response body") {
		t.Errorf("large response: err = %v", err)
	}
}

type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("network down")
}

func TestRecordTransportError(t *testing.T) {
	rec, err := New(Options{Path: filepath.Join(t.TempDir(), "c.json"), Mode: Record, Transport: failingTransport{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := do(t, rec, "GET", "http://x", "", nil); err == nil || !strings.Contains(err.Error(), "network down") {
		t.Errorf("err = %v", err)
	}
}

func TestSaveError(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	rec, err := New(Options{Path: filepath.Join(file, "c.json"), Mode: Record})
	if err != nil {
		t.Fatal(err)
	}
	if err := rec.Save(); err == nil {
		t.Error("Save into a file path succeeded")
	}
}

func TestModeString(t *testing.T) {
	for m, want := range map[Mode]string{Replay: "replay", Record: "record", Mode(7): "Mode(7)"} {
		if got := m.String(); got != want {
			t.Errorf("%d.String() = %q, want %q", int(m), got, want)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(`{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x","body_sha256":""},"response":{"status_code":200,"body":"aGk=","body_encoding":"base64"}}]}`))
	f.Add([]byte(`{"version":1}`))
	f.Add([]byte(`[]`))
	f.Fuzz(func(t *testing.T, data []byte) {
		c, err := Parse(data)
		if err != nil {
			return
		}
		for _, in := range c.Interactions {
			if _, err := decodeBody(in.Response.Body, in.Response.BodyEncoding); err != nil {
				t.Fatalf("Parse accepted an undecodable body: %v", err)
			}
		}
	})
}

func writeCassette(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}
