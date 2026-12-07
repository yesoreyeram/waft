package cassette

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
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
		{"trailing bracket", `{"version":1}]`, "unexpected data"},
		{"trailing brace", `{"version":1}}`, "unexpected data"},
		{"trailing space", "{\"version\":1}\n \t", ""},
		{"content length", `{"version":1,"interactions":[{"request":{"method":"HEAD","url":"http://x"},"response":{"status_code":200,"content_length":-1}}]}`, ""},
		{"bad content length", `{"version":1,"interactions":[{"request":{"method":"HEAD","url":"http://x"},"response":{"status_code":200,"content_length":-2}}]}`, "invalid content length"},
		{"no method", `{"version":1,"interactions":[{"request":{"url":"http://x"},"response":{"status_code":200}}]}`, "method and url"},
		{"status", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":42}}]}`, "invalid status"},
		{"encoding", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x","body_encoding":"rot13"},"response":{"status_code":200}}]}`, "unknown body encoding"},
		{"proto", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":200,"proto":"HTTP/2.0","proto_major":2}}]}`, ""},
		{"bad proto", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":200,"proto":"HTTP/x"}}]}`, "invalid protocol"},
		{"proto mismatch", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":200,"proto":"HTTP/1.1","proto_major":2,"proto_minor":0}}]}`, "invalid protocol"},
		{"version without proto", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":200,"proto_major":1}}]}`, "invalid protocol"},
		{"status line", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":599,"status":"599 Custom Reason"}}]}`, ""},
		{"status mismatch", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":200,"status":"404 Not Found"}}]}`, "status line"},
		{"status no reason", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":200,"status":"200"}}]}`, ""},
		{"transfer encoding", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":200,"transfer_encoding":["chunked"]}}]}`, ""},
		{"bad transfer encoding", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":200,"transfer_encoding":[""]}}]}`, "transfer encoding"},
		{"base64", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":200,"body":"!!","body_encoding":"base64"}}]}`, "invalid base64"},
		{"digest of another body", `{"version":1,"interactions":[{"request":{"method":"POST","url":"http://x","body":"changed","body_sha256":"` + hash(nil) + `"},"response":{"status_code":200}}]}`, "does not match the request body"},
		{"digest matches body", `{"version":1,"interactions":[{"request":{"method":"POST","url":"http://x","body":"hi","body_sha256":"` + hash([]byte("hi")) + `"},"response":{"status_code":200}}]}`, ""},
		{"digest without body", `{"version":1,"interactions":[{"request":{"method":"POST","url":"http://x","body_sha256":"` + hash([]byte("hi")) + `"},"response":{"status_code":200}}]}`, ""},
		{"uppercase digest", `{"version":1,"interactions":[{"request":{"method":"POST","url":"http://x","body_sha256":"` + strings.ToUpper(hash(nil)) + `"},"response":{"status_code":200}}]}`, "lowercase hex"},
		{"header", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x","header":{"x-lower":["ok"]}},"response":{"status_code":200,"header":{"Content-Type":["text/plain"]},"trailer":{"X-Sum":["1"]}}}]}`, ""},
		{"lowercase response header", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":200,"header":{"content-type":["text/plain"]}}}]}`, "canonical form"},
		{"lowercase trailer", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":200,"trailer":{"x-sum":["1"]}}}]}`, "canonical form"},
		{"bad header name", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x","header":{"A B":["v"]}},"response":{"status_code":200}}]}`, "invalid header name"},
		{"empty header name", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":200,"header":{"":["v"]}}}]}`, "invalid header name"},
		{"header value newline", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":200,"header":{"X-A":["a\r\nX-B: b"]}}}]}`, "control character"},
		{"header value tab", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":200,"header":{"X-A":["a\tb"]}}}]}`, ""},
		{"header value control", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":200,"header":{"X-A":["a\u0001b"]}}}]}`, "control character"},
		{"header value DEL", `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x","header":{"X-A":["a\u007fb"]}},"response":{"status_code":200}}]}`, "control character"},
		{"short digest", `{"version":1,"interactions":[{"request":{"method":"POST","url":"http://x","body_sha256":"abc"},"response":{"status_code":200}}]}`, "lowercase hex"},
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
	f.Add([]byte(`{"version":1}]`))
	f.Add([]byte(`{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x"},"response":{"status_code":200,"trailer":{"X-Digest":["abc"]}}}]}`))
	f.Add([]byte(`{"version":1,"interactions":[{"request":{"method":"HEAD","url":"http://x"},"response":{"status_code":200,"content_length":42}}]}`))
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

func writeCassette(t testing.TB, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSaveConcurrent(t *testing.T) {
	const n = 20
	srv := server(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "c.json")
	rec, err := New(Options{Path: path, Mode: Record})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if _, _, err := do(t, rec, "POST", srv.URL, strings.Repeat("x", i*100), nil); err != nil {
				t.Error(err)
			}
			if err := rec.Save(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Parse(data)
	if err != nil {
		t.Fatalf("concurrent saves left an invalid cassette: %v", err)
	}
	// The last save to finish writes every interaction.
	if len(c.Interactions) != n {
		t.Errorf("cassette has %d interactions, want %d", len(c.Interactions), n)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("directory holds %d files, want only the cassette", len(entries))
	}
}

func TestSaveTooLarge(t *testing.T) {
	srv := server(t)
	path := filepath.Join(t.TempDir(), "c.json")
	rec, err := New(Options{Path: path, Mode: Record})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := do(t, rec, "GET", srv.URL, "", nil); err != nil {
		t.Fatal(err)
	}
	if err := rec.Save(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// A limit of exactly the encoded size (with its trailing newline) is
	// accepted; one byte less is refused and the old file is kept.
	rec.maxFile = int64(len(data))
	if err := rec.Save(); err != nil {
		t.Errorf("Save at the limit = %v", err)
	}
	rec.maxFile = int64(len(data)) - 1
	if err := rec.Save(); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("Save over the limit = %v, want size error", err)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(after, data) {
		t.Error("a refused Save changed the cassette")
	}
}

func TestWriteFileAtomicErrors(t *testing.T) {
	dir := t.TempDir()
	if err := writeFileAtomic(filepath.Join(dir, "missing", "c.json"), nil); err == nil {
		t.Error("write into a missing directory succeeded")
	}
	// Renaming a file over a non-empty directory fails; the temporary file
	// must not be left behind.
	target := filepath.Join(dir, "c.json")
	if err := os.MkdirAll(filepath.Join(target, "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(target, []byte("{}")); err == nil {
		t.Error("rename over a directory succeeded")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("directory holds %d entries, want 1", len(entries))
	}
}

func TestReplayResponseBodyLimit(t *testing.T) {
	path := writeCassette(t, `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x/a","body_sha256":"`+hash(nil)+`"},"response":{"status_code":200,"body":"hello"}}]}`)
	play, err := New(Options{Path: path, MaxBodyBytes: 4})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := do(t, play, "GET", "http://x/a", "", nil); err == nil || !strings.Contains(err.Error(), "larger than 4 bytes") {
		t.Errorf("err = %v, want body limit error", err)
	}
	if q := play.pending[matchKey{"GET", "http://x/a", hash(nil)}]; len(q) != 1 {
		t.Error("a refused interaction was marked as used")
	}
	// Request bodies are bounded in Replay mode as in Record mode.
	if _, _, err := do(t, play, "GET", "http://x/a", "too long", nil); err == nil || !strings.Contains(err.Error(), "request body") {
		t.Errorf("large request: err = %v", err)
	}
}

func TestReplayContentLength(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "42")
		if r.Method != http.MethodHead {
			_, _ = io.WriteString(w, strings.Repeat("a", 42))
		}
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "c.json")
	rec, err := New(Options{Path: path, Mode: Record})
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"HEAD", "GET"} {
		if _, _, err := do(t, rec, method, srv.URL, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := rec.Save(); err != nil {
		t.Fatal(err)
	}
	play, err := New(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"HEAD", "GET"} {
		resp, _, err := do(t, play, method, srv.URL, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if resp.ContentLength != 42 {
			t.Errorf("%s: ContentLength = %d, want 42", method, resp.ContentLength)
		}
	}

	// A cassette without content_length falls back to the body length.
	legacy := writeCassette(t, `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x/a","body_sha256":"`+hash(nil)+`"},"response":{"status_code":200,"body":"ok"}}]}`)
	play, err = New(Options{Path: legacy})
	if err != nil {
		t.Fatal(err)
	}
	resp, _, err := do(t, play, "GET", "http://x/a", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.ContentLength != 2 {
		t.Errorf("legacy ContentLength = %d, want 2", resp.ContentLength)
	}
}

// funcTransport adapts a function to http.RoundTripper.
type funcTransport func(*http.Request) (*http.Response, error)

func (f funcTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// countingBody fails on every Close after the first.
type countingBody struct {
	io.Reader
	closes int
}

func (b *countingBody) Close() error {
	b.closes++
	if b.closes > 1 {
		return errors.New("closed twice")
	}
	return nil
}

func TestRecordClosesResponseBodyOnce(t *testing.T) {
	body := &countingBody{Reader: strings.NewReader("ok")}
	next := funcTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: body, ContentLength: 2, Request: r}, nil
	})
	rec, err := New(Options{Path: filepath.Join(t.TempDir(), "c.json"), Mode: Record, Transport: next})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := do(t, rec, "GET", "http://x", "", nil); err != nil {
		t.Fatal(err)
	}
	if body.closes != 1 {
		t.Errorf("response body closed %d times, want 1", body.closes)
	}
}

func TestRecordKeepsNoBody(t *testing.T) {
	var got io.ReadCloser
	next := funcTransport(func(r *http.Request) (*http.Response, error) {
		got = r.Body
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
	})
	rec, err := New(Options{Path: filepath.Join(t.TempDir(), "c.json"), Mode: Record, Transport: next})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest("POST", "http://x", strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if req.Body != http.NoBody {
		t.Fatal("test setup: want an http.NoBody request")
	}
	resp, err := rec.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got != http.NoBody {
		t.Errorf("forwarded body = %T, want http.NoBody so Content-Length: 0 is sent", got)
	}
}

func TestRecordContentLengthNotAliased(t *testing.T) {
	srv := server(t)
	rec, err := New(Options{Path: filepath.Join(t.TempDir(), "c.json"), Mode: Record})
	if err != nil {
		t.Fatal(err)
	}
	resp, _, err := do(t, rec, "GET", srv.URL, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := resp.ContentLength
	resp.ContentLength = 12345
	if got := *rec.interactions[0].Response.ContentLength; got != want {
		t.Errorf("recorded ContentLength = %d after the caller changed the response, want %d", got, want)
	}
}

func TestTrailers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Trailer", "X-Digest, X-Api-Key")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "chunk")
		w.(http.Flusher).Flush() // forces chunked encoding
		w.Header().Set("X-Digest", "sha-256=abc")
		w.Header().Set("X-Api-Key", "k3y")
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "c.json")
	rec, err := New(Options{Path: path, Mode: Record})
	if err != nil {
		t.Fatal(err)
	}
	resp, body, err := do(t, rec, "GET", srv.URL, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if body != "chunk" || resp.Trailer.Get("X-Digest") != "sha-256=abc" || resp.Trailer.Get("X-Api-Key") != "k3y" {
		t.Fatalf("record: body %q, trailer %v", body, resp.Trailer)
	}
	if err := rec.Save(); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); bytes.Contains(data, []byte("k3y")) {
		t.Error("cassette contains a secret trailer value")
	}
	play, err := New(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	resp, _, err = do(t, play, "GET", srv.URL, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Trailer.Get("X-Digest") != "sha-256=abc" || resp.Trailer.Get("X-Api-Key") != Redacted {
		t.Errorf("replayed trailer = %v", resp.Trailer)
	}
}

func TestRecordBudget(t *testing.T) {
	srv := server(t)
	rec, err := New(Options{Path: filepath.Join(t.TempDir(), "c.json"), Mode: Record})
	if err != nil {
		t.Fatal(err)
	}
	rec.maxFile = 2000
	var n int
	for ; n < 100; n++ {
		if _, _, err = do(t, rec, "POST", srv.URL, strings.Repeat("x", 100), nil); err != nil {
			break
		}
	}
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("after %d requests: err = %v, want a budget error", n, err)
	}
	if n == 0 || len(rec.interactions) != n {
		t.Errorf("retained %d interactions after %d successful requests", len(rec.interactions), n)
	}
	// What was retained still fits the file limit.
	if err := rec.Save(); err != nil {
		t.Fatalf("Save after the budget error: %v", err)
	}
	if info, err := os.Stat(rec.path); err != nil || info.Size() != rec.size {
		t.Errorf("cassette is %v bytes (%v), budget counted %d", info.Size(), err, rec.size)
	}
}

func TestEmptyMethodIsGET(t *testing.T) {
	srv := server(t)
	path := filepath.Join(t.TempDir(), "c.json")
	rec, err := New(Options{Path: path, Mode: Record})
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"", "GET"} {
		req, err := http.NewRequest("GET", srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Method = method
		resp, err := rec.RoundTrip(req)
		if err != nil {
			t.Fatalf("record %q: %v", method, err)
		}
		resp.Body.Close()
		if req.Method != method {
			t.Errorf("caller's request method changed to %q", req.Method)
		}
	}
	if got := rec.interactions[0].Request.Method; got != "GET" {
		t.Errorf("recorded method = %q, want GET", got)
	}
	if err := rec.Save(); err != nil {
		t.Fatal(err)
	}
	play, err := New(Options{Path: path})
	if err != nil {
		t.Fatalf("replay cassette recorded with an empty method: %v", err)
	}
	for _, method := range []string{"GET", ""} {
		req, err := http.NewRequest("GET", srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Method = method
		resp, err := play.RoundTrip(req)
		if err != nil {
			t.Fatalf("replay %q: %v", method, err)
		}
		resp.Body.Close()
		if req.Method != method {
			t.Errorf("caller's request method changed to %q", req.Method)
		}
	}
}

// pipeBody is a request body that blocks until written to or closed, and
// counts its Close calls.
type pipeBody struct {
	*io.PipeReader
	closes int
}

func (b *pipeBody) Close() error {
	b.closes++
	return b.PipeReader.Close()
}

func TestRequestBodyReadHonoursContext(t *testing.T) {
	for _, mode := range []Mode{Record, Replay} {
		t.Run(mode.String(), func(t *testing.T) {
			path := writeCassette(t, `{"version":1,"interactions":[]}`)
			rt, err := New(Options{Path: path, Mode: mode, Transport: funcTransport(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("must not be called")
			})})
			if err != nil {
				t.Fatal(err)
			}
			pr, pw := io.Pipe()
			defer pw.Close()
			body := &pipeBody{PipeReader: pr}
			ctx, cancel := context.WithCancel(context.Background())
			req, err := http.NewRequestWithContext(ctx, "POST", "http://x", body)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := rt.RoundTrip(req)
				done <- err
			}()
			time.Sleep(10 * time.Millisecond)
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Errorf("err = %v, want context.Canceled", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("RoundTrip blocked after the context was cancelled")
			}
			if body.closes != 1 {
				t.Errorf("request body closed %d times, want 1", body.closes)
			}
		})
	}
}

func TestReplayHonoursContext(t *testing.T) {
	path := writeCassette(t, `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x/a","body_sha256":"`+hash(nil)+`"},"response":{"status_code":200,"body":"ok"}}]}`)
	play, err := New(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", "http://x/a", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := play.RoundTrip(req); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled request: err = %v, want context.Canceled", err)
	}
	if _, body, err := do(t, play, "GET", "http://x/a", "", nil); err != nil || body != "ok" {
		t.Errorf("interaction not available after a cancelled request: %q, %v", body, err)
	}
}

func TestReplayProtoAndUncompressed(t *testing.T) {
	next := funcTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: 200, Proto: "HTTP/2.0", ProtoMajor: 2, ProtoMinor: 0,
			Uncompressed: true, Header: http.Header{}, Body: http.NoBody, Request: r,
		}, nil
	})
	path := filepath.Join(t.TempDir(), "c.json")
	rec, err := New(Options{Path: path, Mode: Record, Transport: next})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := do(t, rec, "GET", "http://x", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := rec.Save(); err != nil {
		t.Fatal(err)
	}
	play, err := New(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	resp, _, err := do(t, play, "GET", "http://x", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Proto != "HTTP/2.0" || resp.ProtoMajor != 2 || resp.ProtoMinor != 0 || !resp.Uncompressed {
		t.Errorf("replayed %s %d.%d uncompressed=%v, want HTTP/2.0 2.0 uncompressed=true",
			resp.Proto, resp.ProtoMajor, resp.ProtoMinor, resp.Uncompressed)
	}

	// A cassette without these fields replays as HTTP/1.1, not uncompressed.
	legacy := writeCassette(t, `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x/a","body_sha256":"`+hash(nil)+`"},"response":{"status_code":200}}]}`)
	play, err = New(Options{Path: legacy})
	if err != nil {
		t.Fatal(err)
	}
	resp, _, err = do(t, play, "GET", "http://x/a", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Proto != "HTTP/1.1" || resp.ProtoMajor != 1 || resp.ProtoMinor != 1 || resp.Uncompressed {
		t.Errorf("legacy replayed %s %d.%d uncompressed=%v, want HTTP/1.1 1.1 uncompressed=false",
			resp.Proto, resp.ProtoMajor, resp.ProtoMinor, resp.Uncompressed)
	}
}

func TestReplayCancelledWhileWaitingKeepsInteraction(t *testing.T) {
	path := writeCassette(t, `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x/a","body_sha256":"`+hash(nil)+`"},"response":{"status_code":200,"body":"ok"}}]}`)
	play, err := New(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, "GET", "http://x/a", nil)
	if err != nil {
		t.Fatal(err)
	}
	play.mu.Lock() // another replay holds the lock
	done := make(chan error, 1)
	go func() {
		_, err := play.RoundTrip(req)
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	play.mu.Unlock()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("request cancelled while waiting: err = %v, want context.Canceled", err)
	}
	if _, body, err := do(t, play, "GET", "http://x/a", "", nil); err != nil || body != "ok" {
		t.Errorf("interaction not available after a cancelled request: %q, %v", body, err)
	}
}

// eofOnCloseBody blocks reads until it is closed, then reports io.EOF, like
// a body that treats a cancelled stream as a clean end.
type eofOnCloseBody struct {
	once   sync.Once
	closed chan struct{}
}

func (b *eofOnCloseBody) Read([]byte) (int, error) {
	<-b.closed
	return 0, io.EOF
}

func (b *eofOnCloseBody) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

func TestReadBodyCancelledWithEOF(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	body := &eofOnCloseBody{closed: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := readBody(ctx, body, 1<<20)
		done <- err
	}()
	time.Sleep(10 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled (a truncated body must not count as read)", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("readBody blocked after the context was cancelled")
	}
}

func TestReplayServesIdenticalRequestsInOrder(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"version":1,"interactions":[`)
	const n = 3
	for i := range n {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"request":{"method":"GET","url":"http://x/a","body_sha256":"%s"},"response":{"status_code":200,"body":"r%d"}}`, hash(nil), i)
	}
	b.WriteString(`,{"request":{"method":"GET","url":"http://x/b","body_sha256":"` + hash(nil) + `"},"response":{"status_code":200,"body":"b"}}]}`)
	play, err := New(Options{Path: writeCassette(t, b.String())})
	if err != nil {
		t.Fatal(err)
	}
	if _, body, err := do(t, play, "GET", "http://x/b", "", nil); err != nil || body != "b" {
		t.Fatalf("b: %q, %v", body, err)
	}
	for i := range n {
		if _, body, err := do(t, play, "GET", "http://x/a", "", nil); err != nil || body != fmt.Sprintf("r%d", i) {
			t.Fatalf("request %d: %q, %v", i, body, err)
		}
	}
	if _, _, err := do(t, play, "GET", "http://x/a", "", nil); err == nil {
		t.Error("a fourth request was served; want no unused interaction")
	}
}

// BenchmarkReplayLongCassette replays every interaction of a long cassette;
// the cost per request should not grow with the cassette's length.
func BenchmarkReplayLongCassette(b *testing.B) {
	for _, n := range []int{100, 2000} {
		var sb strings.Builder
		sb.WriteString(`{"version":1,"interactions":[`)
		for i := range n {
			if i > 0 {
				sb.WriteString(",")
			}
			fmt.Fprintf(&sb, `{"request":{"method":"GET","url":"http://x/%d","body_sha256":"%s"},"response":{"status_code":200,"body":"ok"}}`, i, hash(nil))
		}
		sb.WriteString("]}")
		path := writeCassette(b, sb.String())
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			for b.Loop() {
				play, err := New(Options{Path: path})
				if err != nil {
					b.Fatal(err)
				}
				for i := n - 1; i >= 0; i-- { // last first: the worst case for a scan
					req, _ := http.NewRequest("GET", fmt.Sprintf("http://x/%d", i), nil)
					resp, err := play.RoundTrip(req)
					if err != nil {
						b.Fatal(err)
					}
					resp.Body.Close()
				}
			}
		})
	}
}

func TestReplayStatusAndTransferEncoding(t *testing.T) {
	next := funcTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			Status: "599 Network Connect Timeout Error", StatusCode: 599,
			Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
			TransferEncoding: []string{"chunked"},
			Close:            true,
			Header:           http.Header{}, Body: http.NoBody, Request: r,
		}, nil
	})
	path := filepath.Join(t.TempDir(), "c.json")
	rec, err := New(Options{Path: path, Mode: Record, Transport: next})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := do(t, rec, "GET", "http://x", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := rec.Save(); err != nil {
		t.Fatal(err)
	}
	play, err := New(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	resp, _, err := do(t, play, "GET", "http://x", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != "599 Network Connect Timeout Error" {
		t.Errorf("Status = %q, want the recorded reason phrase", resp.Status)
	}
	if !slices.Equal(resp.TransferEncoding, []string{"chunked"}) {
		t.Errorf("TransferEncoding = %v, want [chunked]", resp.TransferEncoding)
	}
	if !resp.Close {
		t.Error("Close = false, want the recorded true")
	}
	// Older cassettes without the fields still replay with defaults.
	legacy := writeCassette(t, `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x/a","body_sha256":"`+hash(nil)+`"},"response":{"status_code":404}}]}`)
	old, err := New(Options{Path: legacy})
	if err != nil {
		t.Fatal(err)
	}
	if resp, _, err := do(t, old, "GET", "http://x/a", "", nil); err != nil || resp.Status != "404 Not Found" || resp.TransferEncoding != nil || resp.Close {
		t.Errorf("legacy: status %q, transfer encoding %v, err %v", resp.Status, resp.TransferEncoding, err)
	}
}

func TestReadBodyMaxInt64Limit(t *testing.T) {
	data, err := readBody(context.Background(), io.NopCloser(strings.NewReader("hello")), math.MaxInt64)
	if err != nil || string(data) != "hello" {
		t.Errorf("readBody with MaxInt64 limit = %q, %v; want the whole body", data, err)
	}
}

// TestReplayDerivesRequestDigest checks that a hand-written interaction
// without a digest matches its own body only, so replay never serves a
// response recorded for a different request.
func TestReplayDerivesRequestDigest(t *testing.T) {
	path := writeCassette(t, `{"version":1,"interactions":[{"request":{"method":"POST","url":"http://x/a","body":"hi"},"response":{"status_code":200,"body":"ok"}}]}`)
	play, err := New(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := do(t, play, "POST", "http://x/a", "", nil); err == nil {
		t.Error("an empty body matched an interaction for body \"hi\"")
	}
	if _, got, err := do(t, play, "POST", "http://x/a", "hi", nil); err != nil || got != "ok" {
		t.Errorf("replay = %q, %v", got, err)
	}
}

// fakeTransport answers every request with a copy of resp.
type fakeTransport struct{ resp http.Response }

func (f fakeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := f.resp
	r.Body = io.NopCloser(strings.NewReader("ok"))
	r.Request = req
	return &r, nil
}

// TestRecordRejectsWhatParseRejects checks that recording never keeps an
// interaction a saved cassette could not replay.
func TestRecordRejectsWhatParseRejects(t *testing.T) {
	ok := http.Response{StatusCode: 200, Status: "200 OK", Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{}}
	bad := map[string]func(r *http.Response){
		"lowercase header": func(r *http.Response) { r.Header = http.Header{"content-type": {"x"}} },
		"control in value": func(r *http.Response) { r.Header = http.Header{"X-A": {"a\x01"}} },
		"status mismatch":  func(r *http.Response) { r.Status = "404 Not Found" },
		"status code":      func(r *http.Response) { r.StatusCode, r.Status = 42, "42 Odd" },
		"latin-1 value":    func(r *http.Response) { r.Header = http.Header{"X-A": {"caf\xe9"}} },
		"latin-1 trailer":  func(r *http.Response) { r.Trailer = http.Header{"X-A": {"caf\xe9"}} },
		"latin-1 reason":   func(r *http.Response) { r.Status = "200 \xff" },
		"content length":   func(r *http.Response) { r.ContentLength = -5 },
	}
	for name, change := range bad {
		t.Run(name, func(t *testing.T) {
			resp := ok
			change(&resp)
			path := filepath.Join(t.TempDir(), "c.json")
			rec, err := New(Options{Path: path, Mode: Record, Transport: fakeTransport{resp}})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := do(t, rec, "GET", "http://x/a", "", nil); err == nil || !strings.Contains(err.Error(), "cannot record") {
				t.Errorf("record = %v, want an error", err)
			}
			if err := rec.Save(); err != nil {
				t.Fatal(err)
			}
			if _, err := New(Options{Path: path}); err != nil {
				t.Errorf("saved cassette does not load: %v", err)
			}
		})
	}
}

// TestCancelledBodylessRequest checks that a done context fails a request
// without a body in both modes, as it fails one with a body, and that
// record mode never forwards it.
func TestCancelledBodylessRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	forwarded := false
	next := roundTripFunc(func(*http.Request) (*http.Response, error) {
		forwarded = true
		return nil, errors.New("unexpected")
	})
	rec, err := New(Options{Path: filepath.Join(t.TempDir(), "c.json"), Mode: Record, Transport: next})
	if err != nil {
		t.Fatal(err)
	}
	play, err := New(Options{Path: writeCassette(t, `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x/a"},"response":{"status_code":200}}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	for name, rt := range map[string]http.RoundTripper{"record": rec, "replay": play} {
		for _, body := range []io.Reader{nil, http.NoBody} {
			req, _ := http.NewRequestWithContext(ctx, "GET", "http://x/a", body)
			if _, err := rt.RoundTrip(req); !errors.Is(err, context.Canceled) {
				t.Errorf("%s: RoundTrip = %v, want context.Canceled", name, err)
			}
		}
	}
	if forwarded {
		t.Error("record mode forwarded a cancelled request")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type idleCloser struct {
	roundTripFunc
	closed int
}

func (c *idleCloser) CloseIdleConnections() { c.closed++ }

func TestCloseIdleConnections(t *testing.T) {
	next := &idleCloser{}
	rec, err := New(Options{Path: filepath.Join(t.TempDir(), "c.json"), Mode: Record, Transport: next})
	if err != nil {
		t.Fatal(err)
	}
	(&http.Client{Transport: rec}).CloseIdleConnections()
	if next.closed != 1 {
		t.Errorf("CloseIdleConnections forwarded %d times, want 1", next.closed)
	}
}

func TestResponseBodyHonoursContext(t *testing.T) {
	path := writeCassette(t, `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x/a","body_sha256":"`+hash(nil)+`"},"response":{"status_code":200,"body":"ok"}}]}`)
	play, err := New(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	upstream := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok")), ContentLength: 2, Request: r}, nil
	})
	rec, err := New(Options{Path: filepath.Join(t.TempDir(), "c.json"), Mode: Record, Transport: upstream})
	if err != nil {
		t.Fatal(err)
	}
	for name, tr := range map[string]*Transport{"replay": play, "record": rec} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			req, err := http.NewRequestWithContext(ctx, "GET", "http://x/a", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := tr.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			cancel()
			if _, err := io.ReadAll(resp.Body); !errors.Is(err, context.Canceled) {
				t.Errorf("reading the body after cancel: err = %v, want context.Canceled", err)
			}
		})
	}
}

func TestReplayCancelledWhileWaitingReportsCancellation(t *testing.T) {
	path := writeCassette(t, `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x/a","body_sha256":"`+hash(nil)+`"},"response":{"status_code":200,"body":"ok"}}]}`)
	play, err := New(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, "GET", "http://x/a", nil)
	if err != nil {
		t.Fatal(err)
	}
	play.mu.Lock() // another replay holds the lock
	done := make(chan error, 1)
	go func() {
		_, err := play.RoundTrip(req)
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	clear(play.pending) // and uses the only interaction
	cancel()
	play.mu.Unlock()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("request cancelled while waiting: err = %v, want context.Canceled, not a mismatch", err)
	}
}

func TestReplayHeaderlessResponseHasHeaderMap(t *testing.T) {
	path := writeCassette(t, `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x/a","body_sha256":"`+hash(nil)+`"},"response":{"status_code":204}}]}`)
	play, err := New(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest("GET", "http://x/a", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := play.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header == nil {
		t.Fatal("replayed response has a nil Header")
	}
	resp.Header.Set("X-Added", "1") // must not panic
}

func TestResponseBodyReadAfterClose(t *testing.T) {
	path := writeCassette(t, `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x/a","body_sha256":"`+hash(nil)+`"},"response":{"status_code":200,"body":"ok"}}]}`)
	play, err := New(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	upstream := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok")), ContentLength: 2, Request: r}, nil
	})
	rec, err := New(Options{Path: filepath.Join(t.TempDir(), "c.json"), Mode: Record, Transport: upstream})
	if err != nil {
		t.Fatal(err)
	}
	for name, tr := range map[string]*Transport{"replay": play, "record": rec} {
		t.Run(name, func(t *testing.T) {
			req, err := http.NewRequest("GET", "http://x/a", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := tr.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			if err := resp.Body.Close(); err != nil {
				t.Fatal(err)
			}
			if n, err := resp.Body.Read(make([]byte, 8)); n != 0 || err == nil || err == io.EOF {
				t.Errorf("read after Close = %d, %v; want an error", n, err)
			}
		})
	}
}

func TestParseRejectsInjectableStatusAndCodings(t *testing.T) {
	for name, resp := range map[string]string{
		"CRLF in status":  `{"status_code":200,"status":"200 OK\r\nX-Injected: yes"}`,
		"LF in status":    `{"status_code":200,"status":"200 OK\nX-Injected: yes"}`,
		"NUL in status":   `{"status_code":200,"status":"200 OK\u0000"}`,
		"CRLF in coding":  `{"status_code":200,"transfer_encoding":["chunked\r\nX-Injected: yes"]}`,
		"space in coding": `{"status_code":200,"transfer_encoding":["a b"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			data := `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x/a","body_sha256":"` + hash(nil) + `"},"response":` + resp + `}]}`
			if _, err := Parse([]byte(data)); err == nil {
				t.Error("Parse accepted a status or transfer coding that http.Response.Write would emit verbatim")
			}
		})
	}
	ok := `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x/a","body_sha256":"` + hash(nil) + `"},"response":{"status_code":200,"status":"200 OK\tfine","transfer_encoding":["chunked"]}}]}`
	if _, err := Parse([]byte(ok)); err != nil {
		t.Errorf("Parse(tab in status, chunked) = %v", err)
	}
}

func TestRecordKeepsRewindability(t *testing.T) {
	// net/http retries a request on a broken reused connection only if it
	// can rewind the body, so recording must offer GetBody exactly when
	// the caller did.
	var hadGetBody bool
	next := funcTransport(func(r *http.Request) (*http.Response, error) {
		hadGetBody = r.GetBody != nil
		if r.GetBody != nil {
			b, err := r.GetBody()
			if err != nil {
				t.Fatal(err)
			}
			got, _ := io.ReadAll(b)
			if string(got) != "payload" {
				t.Errorf("GetBody = %q", got)
			}
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
	})
	rec, err := New(Options{Path: filepath.Join(t.TempDir(), "c.json"), Mode: Record, Transport: next})
	if err != nil {
		t.Fatal(err)
	}
	for _, rewindable := range []bool{false, true} {
		req, err := http.NewRequest("PUT", "http://x", io.NopCloser(strings.NewReader("payload")))
		if err != nil {
			t.Fatal(err)
		}
		if rewindable {
			req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("payload")), nil }
		}
		resp, err := rec.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if hadGetBody != rewindable {
			t.Errorf("caller GetBody %v: forwarded GetBody %v", rewindable, hadGetBody)
		}
	}
}

func TestParseRejectsTextJSONWouldChange(t *testing.T) {
	interaction := func(body string) string {
		return `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x/a","body_sha256":"` + hash(nil) + `"},"response":{"status_code":200,"body":"` + body + `"}}]}`
	}
	for name, data := range map[string]string{
		"invalid UTF-8":       interaction("a\xffb"),
		"lone high surrogate": interaction(`a\ud800b`),
		"lone low surrogate":  interaction(`a\udc00b`),
		"high then non-low":   interaction(`\ud800\u0041`),
		"high at end":         interaction(`\ud800`),
		"invalid in header":   `{"version":1,"interactions":[{"request":{"method":"GET","url":"http://x/a","header":{"X":["\ud800"]},"body_sha256":"` + hash(nil) + `"},"response":{"status_code":200}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(data)); err == nil {
				t.Error("Parse accepted text that encoding/json would replace with U+FFFD")
			}
		})
	}
	// Accepted text decodes to exactly the bytes its escapes stand for.
	for name, tc := range map[string]struct{ body, want string }{
		"surrogate pair":       {`\ud83d\ude00`, "\U0001F600"},
		"upper-case pair":      {`\uD83D\uDE00`, "\U0001F600"},
		"pair after text":      {`a\ud83d\ude00b`, "a\U0001F600b"},
		"two pairs":            {`\ud83d\ude00\ud83d\ude01`, "\U0001F600\U0001F601"},
		"escaped backslash":    {`\\ud800`, `\ud800`},
		"escaped quote":        {`\"\ud83d\ude00`, "\"\U0001F600"},
		"replacement escape":   {`\ufffd`, "\uFFFD"},
		"non-surrogate escape": {`\u0041\u00e9`, "A\u00e9"},
		"literal non-ASCII":    {"caf\u00e9 \U0001F600", "caf\u00e9 \U0001F600"},
	} {
		t.Run(name, func(t *testing.T) {
			c, err := Parse([]byte(interaction(tc.body)))
			if err != nil {
				t.Fatalf("Parse = %v", err)
			}
			if got := c.Interactions[0].Response.Body; got != tc.want {
				t.Errorf("body = %q, want %q", got, tc.want)
			}
		})
	}
	// A high surrogate escape followed by an escaped non-surrogate.
	if _, err := Parse([]byte(interaction(`\ud800\u0041`))); err == nil {
		t.Error("Parse accepted a high surrogate followed by an escaped A")
	}
}

func TestRecordRewindFailsAsTheCallersDoes(t *testing.T) {
	// A caller's GetBody that fails must fail the forwarded rewind too, so
	// net/http gives up on a retry as it would without the recorder; a
	// successful one is closed, and the recorded bytes are sent.
	errRewind := errors.New("cannot rewind")
	var rewindErr error
	var rewound string
	next := funcTransport(func(r *http.Request) (*http.Response, error) {
		b, err := r.GetBody()
		rewindErr = err
		if err == nil {
			got, _ := io.ReadAll(b)
			rewound = string(got)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
	})
	rec, err := New(Options{Path: filepath.Join(t.TempDir(), "c.json"), Mode: Record, Transport: next})
	if err != nil {
		t.Fatal(err)
	}
	for _, fails := range []bool{true, false} {
		closed := false
		req, err := http.NewRequest("PUT", "http://x", io.NopCloser(strings.NewReader("payload")))
		if err != nil {
			t.Fatal(err)
		}
		req.GetBody = func() (io.ReadCloser, error) {
			if fails {
				return nil, errRewind
			}
			return closeRecorder{strings.NewReader("other"), &closed}, nil
		}
		resp, err := rec.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		switch {
		case fails && !errors.Is(rewindErr, errRewind):
			t.Errorf("forwarded GetBody error = %v, want the caller's", rewindErr)
		case !fails && (rewindErr != nil || rewound != "payload" || !closed):
			t.Errorf("forwarded GetBody = %q, %v (caller's body closed: %v), want the recorded body", rewound, rewindErr, closed)
		}
	}
}

type closeRecorder struct {
	io.Reader
	closed *bool
}

func (c closeRecorder) Close() error {
	*c.closed = true
	return nil
}
