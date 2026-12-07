// Package cassette records real HTTP interactions to a JSON file (a
// cassette) and replays them in later test runs, so tests of HTTP clients
// are fast, deterministic and work offline.
//
// A [Transport] is an [http.RoundTripper]. In [Record] mode it forwards each
// request to a real transport and keeps the request and response; [Transport.Save]
// writes them to the cassette. In [Replay] mode it never touches the network:
// it answers each request with the first unused recorded interaction that has
// the same method, URL and request body hash, and returns an error if there
// is none. An empty method means GET, as in net/http. Both modes honour the
// request's context.
//
// Credentials never reach the cassette. The values of the headers
// Authorization, Proxy-Authorization, Cookie, Set-Cookie and X-Api-Key, and
// of any header named in [Options.RedactHeaders], are replaced with
// [Redacted] before anything is written; the same applies to response
// trailers, which are recorded and replayed too. Request and response
// bodies, and URL query parameters, are written as they are, and the SHA-256
// of each request body is written beside it: keep secrets out of them in
// recorded tests.
package cassette

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"
)

// Redacted replaces the value of every sensitive header in a cassette.
const Redacted = "[redacted]"

// DefaultMaxBodyBytes is the largest request or response body a Transport
// reads when [Options.MaxBodyBytes] is zero.
const DefaultMaxBodyBytes = 10 << 20

// maxCassetteBytes bounds the size of a cassette file: Replay mode refuses
// to read a larger one, so Save refuses to write one.
const maxCassetteBytes = 256 << 20

// emptyCassetteBytes starts the Record mode size budget: the encoded
// cassette around its interactions, less the comma the first one lacks.
const emptyCassetteBytes = int64(len("{\n  \"version\": 1,\n  \"interactions\": [\n  ]\n}\n")) - 1

// encodedSize approximates the bytes an interaction adds to an encoded
// cassette: its indented JSON plus the separator before it.
func encodedSize(in Interaction) int64 {
	data, _ := json.MarshalIndent(in, "    ", "  ") // strings and headers always encode
	return int64(len(data)) + int64(len(",\n    "))
}

// formatVersion is written to every cassette so the format can evolve.
const formatVersion = 1

// defaultRedactHeaders are always redacted, whatever the options say.
func defaultRedactHeaders() []string {
	return []string{"Authorization", "Proxy-Authorization", "Cookie", "Set-Cookie", "X-Api-Key"}
}

// Mode selects whether a [Transport] records or replays.
type Mode int

const (
	// Replay serves responses from the cassette and never uses the network.
	Replay Mode = iota
	// Record forwards requests to a real transport and records them.
	Record
)

// String returns "replay" or "record".
func (m Mode) String() string {
	switch m {
	case Replay:
		return "replay"
	case Record:
		return "record"
	default:
		return fmt.Sprintf("Mode(%d)", int(m))
	}
}

// Options configure a [Transport].
type Options struct {
	// Path is the cassette file, for example "testdata/github.json".
	Path string
	// Mode is Replay (the default) or Record.
	Mode Mode
	// Transport handles requests in Record mode. If nil,
	// [http.DefaultTransport] is used. It is not used in Replay mode.
	Transport http.RoundTripper
	// RedactHeaders lists extra header names (case-insensitive) whose
	// values are replaced with [Redacted]. The default sensitive headers
	// are always redacted.
	RedactHeaders []string
	// MaxBodyBytes bounds each request and response body. Zero means
	// [DefaultMaxBodyBytes]. A larger body is an error.
	MaxBodyBytes int64
}

// Transport is an [http.RoundTripper] that records or replays HTTP
// interactions. It is safe for concurrent use. Create one with [New].
type Transport struct {
	path    string
	mode    Mode
	next    http.RoundTripper
	redact  map[string]bool // canonical header names
	maxBody int64
	maxFile int64 // maxCassetteBytes; a field so tests can lower it

	saveMu sync.Mutex // serialises Save calls, held across encode and write

	mu           sync.Mutex
	interactions []Interaction
	size         int64              // Record mode: approximate encoded size of the cassette
	pending      map[matchKey][]int // Replay mode: unused interactions per request, in file order
}

// New returns a Transport for opts. In Replay mode it reads the cassette
// at opts.Path and fails if it is missing or invalid.
func New(opts Options) (*Transport, error) {
	if opts.Path == "" {
		return nil, errors.New("cassette: path is required")
	}
	t := &Transport{
		path:    opts.Path,
		mode:    opts.Mode,
		next:    opts.Transport,
		redact:  make(map[string]bool),
		maxBody: opts.MaxBodyBytes,
		maxFile: maxCassetteBytes,
		size:    emptyCassetteBytes,
	}
	if t.next == nil {
		t.next = http.DefaultTransport
	}
	if t.maxBody <= 0 {
		t.maxBody = DefaultMaxBodyBytes
	}
	for _, h := range append(defaultRedactHeaders(), opts.RedactHeaders...) {
		t.redact[http.CanonicalHeaderKey(h)] = true
	}
	switch opts.Mode {
	case Record:
	case Replay:
		data, err := readFile(opts.Path, t.maxFile)
		if err != nil {
			return nil, fmt.Errorf("cassette: read %s: %w", opts.Path, err)
		}
		c, err := Parse(data)
		if err != nil {
			return nil, fmt.Errorf("cassette: %s: %w", opts.Path, err)
		}
		t.interactions = c.Interactions
		t.pending = make(map[matchKey][]int)
		for i, in := range c.Interactions {
			k := matchKey{in.Request.Method, in.Request.URL, in.Request.BodySHA256}
			t.pending[k] = append(t.pending[k], i)
		}
	default:
		return nil, fmt.Errorf("cassette: unknown mode %d", int(opts.Mode))
	}
	return t, nil
}

// CloseIdleConnections closes the idle connections of the transport that
// [Record] mode forwards to, if it has that method, as
// [http.Client.CloseIdleConnections] expects of a transport. Replay mode
// holds no connections.
func (t *Transport) CloseIdleConnections() {
	if c, ok := t.next.(interface{ CloseIdleConnections() }); ok && t.mode == Record {
		c.CloseIdleConnections()
	}
}

// RoundTrip records or replays req, depending on the mode.
// An empty method means GET, as in net/http. Reading the request body
// stops when req's context is cancelled.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := readBody(req.Context(), req.Body, t.maxBody)
	if err != nil {
		return nil, fmt.Errorf("cassette: request body: %w", err)
	}
	if req.Method == "" {
		req = req.Clone(req.Context()) // never change the caller's request
		req.Method = http.MethodGet
	}
	if t.mode == Replay {
		return t.replay(req, body)
	}
	return t.record(req, body)
}

// Save writes the recorded interactions to the cassette file, creating its
// directory if needed. It does nothing in Replay mode. Call it when the test
// ends, for example with t.Cleanup.
//
// The file is replaced atomically: it is written to a temporary file in the
// same directory and renamed, so readers never see a partial cassette.
// Concurrent calls are serialised, and the last one writes the latest
// interactions. A cassette larger than Replay mode would read is an error.
// Record mode also tracks the encoded size as it goes: a RoundTrip whose
// interaction would push the cassette past that limit returns an error and
// is not kept, so a long recording cannot exhaust memory first.
func (t *Transport) Save() error {
	if t.mode != Record {
		return nil
	}
	t.saveMu.Lock()
	defer t.saveMu.Unlock()

	t.mu.Lock()
	c := Cassette{Version: formatVersion, Interactions: t.interactions}
	data, err := json.MarshalIndent(c, "", "  ")
	t.mu.Unlock()
	if err != nil {
		return fmt.Errorf("cassette: encode: %w", err)
	}
	data = append(data, '\n')
	if int64(len(data)) > t.maxFile {
		return fmt.Errorf("cassette: encoded cassette is %d bytes, larger than the %d bytes replay accepts", len(data), t.maxFile)
	}
	if err := os.MkdirAll(filepath.Dir(t.path), 0o755); err != nil {
		return fmt.Errorf("cassette: %w", err)
	}
	if err := writeFileAtomic(t.path, data); err != nil {
		return fmt.Errorf("cassette: %w", err)
	}
	return nil
}

// writeFileAtomic writes data to a temporary file next to path and renames
// it over path, so path holds either the old or the new content.
func writeFileAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(0o644)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

func (t *Transport) record(req *http.Request, body []byte) (*http.Response, error) {
	out := req.Clone(req.Context())
	if req.Body != nil && req.Body != http.NoBody {
		out.Body = io.NopCloser(bytes.NewReader(body))
		// Offer a rewind only where the caller did, and only when the
		// caller's own rewind succeeds: net/http retries a request on a
		// broken reused connection only if it can rewind the body, so the
		// recorder must not change which requests are retried. The bytes
		// sent are those read and recorded; the caller's fresh body is
		// closed unread.
		if getBody := req.GetBody; getBody != nil {
			out.GetBody = func() (io.ReadCloser, error) {
				rc, err := getBody()
				if err != nil {
					return nil, err
				}
				if rc != nil {
					rc.Close()
				}
				return io.NopCloser(bytes.NewReader(body)), nil
			}
		}
	}
	resp, err := t.next.RoundTrip(out)
	if err != nil {
		return nil, err
	}
	respBody, err := readBody(req.Context(), resp.Body, t.maxBody) // closes resp.Body
	if err != nil {
		return nil, fmt.Errorf("cassette: response body: %w", err)
	}
	resp.Body = newCtxBody(req.Context(), respBody)
	contentLength := resp.ContentLength // a copy: the caller owns resp

	in := Interaction{
		Request: Request{
			Method:     req.Method,
			URL:        req.URL.String(),
			Header:     t.redactHeader(req.Header),
			BodySHA256: hash(body),
		},
		Response: Response{
			Status:           resp.Status,
			StatusCode:       resp.StatusCode,
			TransferEncoding: slices.Clone(resp.TransferEncoding),
			Proto:            resp.Proto,
			ProtoMajor:       resp.ProtoMajor,
			ProtoMinor:       resp.ProtoMinor,
			Uncompressed:     resp.Uncompressed,
			Close:            resp.Close,
			Header:           t.redactHeader(resp.Header),
			ContentLength:    &contentLength,
		},
	}
	if len(resp.Trailer) > 0 {
		in.Response.Trailer = t.redactHeader(resp.Trailer)
	}
	in.Request.Body, in.Request.BodyEncoding = encodeBody(body)
	in.Response.Body, in.Response.BodyEncoding = encodeBody(respBody)
	// Keep only what Parse accepts, unchanged, so a saved cassette always
	// replays what was recorded. A real server can send header bytes that
	// are not UTF-8; a custom transport can return anything.
	if _, err := checkInteraction(in); err != nil {
		return nil, fmt.Errorf("cassette: cannot record the interaction: %w", err)
	}
	size := encodedSize(in)

	t.mu.Lock()
	defer t.mu.Unlock()
	if t.size+size > t.maxFile {
		return nil, fmt.Errorf("cassette: recording %s %s would make the cassette larger than the %d bytes replay accepts", req.Method, in.Request.URL, t.maxFile)
	}
	t.size += size
	t.interactions = append(t.interactions, in)
	return resp, nil
}

func (t *Transport) replay(req *http.Request, body []byte) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		return nil, err // like a real transport; the interaction stays unused
	}
	method, url, sum := req.Method, req.URL.String(), hash(body)
	key := matchKey{method, url, sum}
	t.mu.Lock()
	defer t.mu.Unlock()
	// The request may have been cancelled while it waited for the lock,
	// and meanwhile another request may have used its interaction: report
	// the cancellation, as a real transport would, not a mismatch.
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	if queue := t.pending[key]; len(queue) > 0 {
		i := queue[0]
		in := t.interactions[i]
		respBody, err := decodeBody(in.Response.Body, in.Response.BodyEncoding)
		if err != nil {
			return nil, fmt.Errorf("cassette: interaction %d: %w", i, err)
		}
		if int64(len(respBody)) > t.maxBody {
			return nil, fmt.Errorf("cassette: interaction %d: response body is larger than %d bytes", i, t.maxBody)
		}
		contentLength := int64(len(respBody))
		if in.Response.ContentLength != nil {
			contentLength = *in.Response.ContentLength
		}
		proto, major, minor := in.Response.Proto, in.Response.ProtoMajor, in.Response.ProtoMinor
		if proto == "" { // recorded before the protocol was kept
			proto, major, minor = "HTTP/1.1", 1, 1
		}
		// Decoding takes time too; a request cancelled meanwhile must
		// leave the interaction for a later one.
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		t.pending[key] = queue[1:]
		header := in.Response.Header.Clone()
		if header == nil { // a real transport always sets a non-nil Header
			header = http.Header{}
		}
		status := in.Response.Status
		if status == "" { // a cassette recorded before Status was kept
			status = fmt.Sprintf("%d %s", in.Response.StatusCode, http.StatusText(in.Response.StatusCode))
		}
		return &http.Response{
			Status:           status,
			StatusCode:       in.Response.StatusCode,
			TransferEncoding: slices.Clone(in.Response.TransferEncoding),
			Proto:            proto,
			ProtoMajor:       major,
			ProtoMinor:       minor,
			Header:           header,
			Trailer:          in.Response.Trailer.Clone(),
			Body:             newCtxBody(req.Context(), respBody),
			ContentLength:    contentLength,
			Uncompressed:     in.Response.Uncompressed,
			Close:            in.Response.Close,
			Request:          req,
		}, nil
	}
	return nil, fmt.Errorf("cassette: no unused interaction in %s for %s %s with body sha256 %s; re-record the cassette",
		t.path, method, url, sum)
}

// matchKey identifies the requests an interaction answers. Replay keeps the
// unused interactions of each key in a queue, so finding one takes constant
// time however long the cassette is.
type matchKey struct{ method, url, bodySHA256 string }

// redactHeader returns a copy of h with sensitive values replaced.
func (t *Transport) redactHeader(h http.Header) http.Header {
	out := h.Clone()
	for name, values := range out {
		if t.redact[http.CanonicalHeaderKey(name)] {
			for i := range values {
				values[i] = Redacted
			}
		}
	}
	return out
}

// Cassette is the content of a cassette file.
type Cassette struct {
	// Version is the file format version, currently 1.
	Version int `json:"version"`
	// Interactions are in the order they were recorded.
	Interactions []Interaction `json:"interactions"`
}

// Interaction is one recorded request and its response.
type Interaction struct {
	Request  Request  `json:"request"`
	Response Response `json:"response"`
}

// Request is a recorded HTTP request.
type Request struct {
	Method string      `json:"method"`
	URL    string      `json:"url"`
	Header http.Header `json:"header,omitempty"`
	// Body is the request body, as text or base64 (see BodyEncoding).
	Body string `json:"body,omitempty"`
	// BodyEncoding is "" for UTF-8 text or "base64" for binary bodies.
	BodyEncoding string `json:"body_encoding,omitempty"`
	// BodySHA256 is the lowercase hex SHA-256 of the request body, used to
	// match requests. Recording writes both the body and this digest. If it
	// is empty, [Parse] computes it from Body; a digest that disagrees with
	// a non-empty Body is an error. A request body may be deleted from a
	// cassette while its digest is kept, and replay still matches it, but
	// the digest is no protection for a short or guessable body (a password
	// or token can be found by hashing candidates): keep such requests out
	// of recorded tests.
	BodySHA256 string `json:"body_sha256"`
}

// Response is a recorded HTTP response.
type Response struct {
	// Status is the status line text, for example "200 OK", including any
	// non-standard reason phrase. If it is absent, replay builds it from
	// StatusCode.
	Status     string `json:"status,omitempty"`
	StatusCode int    `json:"status_code"`
	// TransferEncoding is [http.Response.TransferEncoding], for example
	// ["chunked"].
	TransferEncoding []string `json:"transfer_encoding,omitempty"`
	// Proto, ProtoMajor and ProtoMinor are the protocol of the response,
	// for example "HTTP/2.0", 2 and 0. If Proto is absent, replay uses
	// HTTP/1.1.
	Proto      string `json:"proto,omitempty"`
	ProtoMajor int    `json:"proto_major,omitempty"`
	ProtoMinor int    `json:"proto_minor,omitempty"`
	// Uncompressed reports that the transport decompressed the body, as
	// [http.Response.Uncompressed]. The recorded body is the decompressed one.
	Uncompressed bool `json:"uncompressed,omitempty"`
	// Close is [http.Response.Close]: the server asked to close the
	// connection after this response. Absent means false.
	Close  bool        `json:"close,omitempty"`
	Header http.Header `json:"header,omitempty"`
	// Body is the response body, as text or base64 (see BodyEncoding).
	Body string `json:"body,omitempty"`
	// BodyEncoding is "" for UTF-8 text or "base64" for binary bodies.
	BodyEncoding string `json:"body_encoding,omitempty"`
	// Trailer holds the response trailers, redacted like Header.
	Trailer http.Header `json:"trailer,omitempty"`
	// ContentLength is the original Content-Length of the response, or -1
	// if it was unknown. It differs from the body length for responses such
	// as HEAD. If absent, replay uses the body length.
	ContentLength *int64 `json:"content_length,omitempty"`
}

// Parse decodes and checks a cassette file. Unknown fields, an unsupported
// version, invalid status codes, undecodable bodies and request digests
// that disagree with their body are errors. An empty request digest is
// filled in from the request body (see [Request.BodySHA256]).
func Parse(data []byte) (*Cassette, error) {
	if err := checkJSONText(data); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var c Cassette
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("decode: unexpected data after the cassette")
	}
	if c.Version != formatVersion {
		return nil, fmt.Errorf("unsupported version %d, want %d", c.Version, formatVersion)
	}
	for i, in := range c.Interactions {
		sum, err := checkInteraction(in)
		if err != nil {
			return nil, fmt.Errorf("interaction %d: %w", i, err)
		}
		c.Interactions[i].Request.BodySHA256 = sum
	}
	return &c, nil
}

// checkInteraction checks one interaction as [Parse] does, and returns the
// request digest replay matches it by (see [requestDigest]). Recording
// runs it too, so a saved cassette always parses.
func checkInteraction(in Interaction) (string, error) {
	if in.Request.Method == "" || in.Request.URL == "" {
		return "", errors.New("request method and url are required")
	}
	if in.Response.StatusCode < 100 || in.Response.StatusCode > 999 {
		return "", fmt.Errorf("invalid status code %d", in.Response.StatusCode)
	}
	if err := checkText(in); err != nil {
		return "", err
	}
	if err := checkResponseMeta(in.Response); err != nil {
		return "", err
	}
	if err := checkHeaders(in); err != nil {
		return "", err
	}
	if n := in.Response.ContentLength; n != nil && *n < -1 {
		return "", fmt.Errorf("invalid content length %d", *n)
	}
	if _, err := decodeBody(in.Response.Body, in.Response.BodyEncoding); err != nil {
		return "", err
	}
	reqBody, err := decodeBody(in.Request.Body, in.Request.BodyEncoding)
	if err != nil {
		return "", err
	}
	return requestDigest(in.Request.BodySHA256, reqBody)
}

// checkText rejects strings that JSON cannot carry unchanged: encoding/json
// replaces invalid UTF-8 with U+FFFD, so a recorded header value, status
// line or URL holding such bytes would replay as different text. Bodies
// are not checked: binary bodies are stored as base64.
func checkText(in Interaction) error {
	ss := []string{in.Request.Method, in.Request.URL, in.Response.Status, in.Response.Proto}
	ss = append(ss, in.Response.TransferEncoding...)
	for _, h := range []http.Header{in.Request.Header, in.Response.Header, in.Response.Trailer} {
		for name, values := range h {
			ss = append(ss, name)
			ss = append(ss, values...)
		}
	}
	for _, s := range ss {
		if !utf8.ValidString(s) {
			return errors.New("a method, url, status, protocol or header holds invalid UTF-8, which the JSON cassette cannot keep")
		}
	}
	return nil
}

// checkJSONText rejects text that encoding/json would silently change:
// bytes that are not valid UTF-8, and \u escapes of unpaired UTF-16
// surrogates, both of which it decodes as U+FFFD. A cassette holding
// either would replay different bytes from those written in it.
func checkJSONText(data []byte) error {
	if !utf8.Valid(data) {
		return errors.New("cassette is not valid UTF-8")
	}
	inString := false
	for i := 0; i < len(data); i++ {
		switch c := data[i]; {
		case c == '"':
			inString = !inString
		case c == '\\' && inString:
			if i+1 < len(data) && data[i+1] == 'u' {
				r, ok := hexRune(data, i+2)
				switch {
				case !ok:
					// malformed: left to the JSON decoder
				case r >= 0xd800 && r < 0xdc00:
					lo, ok := rune(0), false
					if i+7 < len(data) && data[i+6] == '\\' && data[i+7] == 'u' {
						lo, ok = hexRune(data, i+8)
					}
					if !ok || lo < 0xdc00 || lo > 0xdfff {
						return errors.New("cassette holds an unpaired UTF-16 surrogate escape")
					}
					i += 6 // the low surrogate's escape
				case r >= 0xdc00 && r <= 0xdfff:
					return errors.New("cassette holds an unpaired UTF-16 surrogate escape")
				}
			}
			i++ // skip the escaped character
		}
	}
	return nil
}

// hexRune decodes the four hex digits at data[i:].
func hexRune(data []byte, i int) (rune, bool) {
	if i+4 > len(data) {
		return 0, false
	}
	n, err := strconv.ParseUint(string(data[i:i+4]), 16, 32)
	return rune(n), err == nil
}

// requestDigest returns the digest replay matches a request body against.
// The digest is derived data, so it may never disagree with a body the
// cassette holds: an absent digest is computed from the body, and a given
// one must be 64 lowercase hex digits and, when the body is not empty,
// its SHA-256. With an empty body the digest stands alone, so a body can
// be deleted from a cassette while requests still match.
func requestDigest(sum string, body []byte) (string, error) {
	if sum == "" {
		return hash(body), nil
	}
	if _, err := hex.DecodeString(sum); err != nil || len(sum) != 2*sha256.Size || strings.ToLower(sum) != sum {
		return "", errors.New("request body_sha256 is not 64 lowercase hex digits")
	}
	if len(body) > 0 && sum != hash(body) {
		return "", errors.New("request body_sha256 does not match the request body")
	}
	return sum, nil
}

// checkHeaders checks the request header and the response header and
// trailer of in (see [checkHeader]); response names must be canonical.
func checkHeaders(in Interaction) error {
	for _, h := range []struct {
		what      string
		h         http.Header
		canonical bool
	}{
		{"request header", in.Request.Header, false},
		{"response header", in.Response.Header, true},
		{"response trailer", in.Response.Trailer, true},
	} {
		if err := checkHeader(h.h, h.canonical); err != nil {
			return fmt.Errorf("%s: %w", h.what, err)
		}
	}
	return nil
}

// checkHeader rejects header names that are not HTTP tokens and values
// holding control characters other than tab, which no HTTP message can
// carry. Recording applies the same check, so a cassette it writes always
// parses. With canonical,
// names must also be in canonical form ([http.CanonicalHeaderKey]), as
// net/http writes response headers: http.Header.Get and Values look up only
// the canonical name, so a replayed "content-type" would read as absent.
// Error messages never quote names or values, which may be secret.
func checkHeader(h http.Header, canonical bool) error {
	for name, values := range h {
		if !isToken(name) {
			return errors.New("invalid header name")
		}
		if canonical && http.CanonicalHeaderKey(name) != name {
			return errors.New("header name is not in canonical form")
		}
		for _, v := range values {
			if !validHeaderValue(v) {
				return errors.New("header value holds a control character")
			}
		}
	}
	return nil
}

// validHeaderValue reports whether v holds no control character other
// than horizontal tab, as net/http requires of the header values it sends.
func validHeaderValue(v string) bool {
	for i := 0; i < len(v); i++ {
		if c := v[i]; (c < ' ' && c != '\t') || c == 0x7f {
			return false
		}
	}
	return true
}

// isToken reports whether s is a non-empty HTTP token (RFC 9110, 5.6.2).
func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0 {
			continue
		}
		return false
	}
	return true
}

// checkResponseMeta rejects response metadata that replay could not serve
// consistently: a protocol whose name and version disagree, a status line
// for another code or holding a control character, or a transfer coding
// that is not an HTTP token. Absent fields are fine.
func checkResponseMeta(r Response) error {
	if r.Proto == "" {
		if r.ProtoMajor != 0 || r.ProtoMinor != 0 {
			return errors.New("invalid protocol: version without a name")
		}
	} else if major, minor, ok := http.ParseHTTPVersion(r.Proto); !ok || major != r.ProtoMajor || minor != r.ProtoMinor {
		return errors.New("invalid protocol: name and version disagree")
	}
	if code := strconv.Itoa(r.StatusCode); r.Status != "" && r.Status != code && !strings.HasPrefix(r.Status, code+" ") {
		return errors.New("status line does not match the status code")
	}
	if !validHeaderValue(r.Status) {
		// http.Response.Write would emit a CR or LF verbatim, injecting
		// header lines.
		return errors.New("status line holds a control character")
	}
	for _, te := range r.TransferEncoding {
		if te == "" {
			return errors.New("empty transfer encoding")
		}
		if !isToken(te) {
			return errors.New("transfer encoding is not an HTTP token")
		}
	}
	return nil
}

// ctxBody is a replayed response body. Like the body of a real response,
// it fails with the request context's error once that context is done,
// even if bytes remain, and with [errBodyClosed] once it is closed, so a
// client that reads after Close fails here as it would against a server.
type ctxBody struct {
	ctx    context.Context
	r      *bytes.Reader
	closed atomic.Bool
}

// errBodyClosed is the error net/http reports for a read after Close.
var errBodyClosed = errors.New("http: read on closed response body")

func newCtxBody(ctx context.Context, b []byte) *ctxBody {
	return &ctxBody{ctx: ctx, r: bytes.NewReader(b)}
}

func (b *ctxBody) Read(p []byte) (int, error) {
	if b.closed.Load() {
		return 0, errBodyClosed
	}
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	return b.r.Read(p)
}

func (b *ctxBody) Close() error {
	b.closed.Store(true)
	return nil
}

// readBody reads all of r and closes it once, failing if it is longer than
// limit. A nil r is an empty body. Cancelling ctx closes r, which unblocks a
// read that is waiting for data; once ctx is cancelled the read fails with
// ctx.Err(), even if the body reported a clean end.
func readBody(ctx context.Context, r io.ReadCloser, limit int64) ([]byte, error) {
	if r == nil || r == http.NoBody {
		// Nothing to read, but a done context still fails, as it does
		// for a request with a body.
		return nil, ctx.Err()
	}
	var once sync.Once
	closeBody := func() { once.Do(func() { r.Close() }) }
	defer closeBody()
	stop := context.AfterFunc(ctx, closeBody)
	defer stop()
	// Read one byte past the limit to detect an oversized body, without
	// overflowing when the limit is math.MaxInt64.
	n := limit
	if n < math.MaxInt64 {
		n++
	}
	data, err := io.ReadAll(io.LimitReader(r, n))
	// Check the context whatever the read returned: a body closed by
	// cancellation may report io.EOF, and its data is then truncated.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("body is larger than %d bytes", limit)
	}
	return data, nil
}

// readFile reads the file at path, failing if it is larger than limit.
func readFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	return readBody(context.Background(), f, limit)
}

func hash(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// encodeBody stores UTF-8 text as is and anything else as base64.
func encodeBody(b []byte) (body, encoding string) {
	if utf8.Valid(b) {
		return string(b), ""
	}
	return base64.StdEncoding.EncodeToString(b), "base64"
}

func decodeBody(body, encoding string) ([]byte, error) {
	switch strings.ToLower(encoding) {
	case "":
		return []byte(body), nil
	case "base64":
		b, err := base64.StdEncoding.DecodeString(body)
		if err != nil {
			return nil, fmt.Errorf("invalid base64 body: %w", err)
		}
		return b, nil
	default:
		return nil, fmt.Errorf("unknown body encoding %q", encoding)
	}
}
