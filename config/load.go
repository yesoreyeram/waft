package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"go.yaml.in/yaml/v3"
)

// MaxFileBytes is the largest configuration file [Load] reads.
const MaxFileBytes = 4 << 20

// Load reads the YAML file at path into dst, which must be a non-nil
// pointer, usually to a struct holding defaults. Fields missing from the
// file keep their current values. See [Decode] for the decoding rules.
func Load(path string, dst any) error {
	data, err := readFile(path, MaxFileBytes)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if err := Decode(data, dst); err != nil {
		return fmt.Errorf("config: %s: %w", path, err)
	}
	return nil
}

// Decode decodes the YAML document in data into dst strictly: keys that do
// not match a field, duplicate keys, values of the wrong type and more than
// one document are errors. Errors give the line number but never the
// offending value, which might be sensitive. Empty input leaves dst
// unchanged.
func Decode(data []byte, dst any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return decodeError(err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("only one YAML document is allowed")
	}
	return nil
}

// decodeError rewrites yaml.v3 errors so they list one problem per line
// and do not quote values from the file.
func decodeError(err error) error {
	var te *yaml.TypeError
	if !errors.As(err, &te) {
		return err
	}
	lines := make([]string, len(te.Errors))
	for i, e := range te.Errors {
		lines[i] = scrubValue(e)
	}
	return &DecodeError{Problems: lines}
}

// DecodeError lists every problem found while decoding a YAML document,
// each prefixed with its line number, for example
// "line 3: field adress not found in type main.HTTP".
type DecodeError struct {
	Problems []string
}

// Error returns the problems, one per line.
func (e *DecodeError) Error() string {
	return strings.Join(e.Problems, "\n")
}

// scrubValue removes the quoted value from a yaml.v3 message such as
// "line 2: cannot unmarshal !!str `hunter2` into int".
func scrubValue(msg string) string {
	start := strings.IndexByte(msg, '`')
	if start < 0 {
		return msg
	}
	end := strings.IndexByte(msg[start+1:], '`')
	if end < 0 {
		return msg
	}
	return strings.TrimRight(msg[:start], " ") + msg[start+1+end+1:]
}

// readFile reads the file at path, failing if it is larger than limit.
func readFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, limit)
	}
	return data, nil
}
