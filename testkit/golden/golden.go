// Package golden compares test output with golden files kept under
// testdata, and rewrites them when asked.
//
// [Assert] reads testdata/<name>.golden and fails the test if it differs from
// the output. To rewrite golden files, the test binary defines an -update
// flag and passes it to Assert with [Update]:
//
//	var update = flag.Bool("update", false, "rewrite golden files")
//
//	func TestRender(t *testing.T) {
//		golden.Assert(t, "render", render(), golden.Update(*update))
//	}
//
// and then runs:
//
//	go test ./... -run TestRender -update
//
// The flag lives in the test binary, not in this package: golden has no
// package-level state, and importing it never registers flags.
package golden

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Dir is the directory, relative to the package under test, that holds
// golden files.
const Dir = "testdata"

// MaxFileBytes bounds the size of a golden file that Assert reads, so a
// stray large file fails the test instead of exhausting memory.
const MaxFileBytes = 64 << 20

// Option configures one [Assert] call.
type Option func(*options)

type options struct {
	update bool
}

// Update makes [Assert] write the output to the golden file instead of
// comparing when on is true. Pass the value of the test binary's -update
// flag, as shown in the package documentation.
func Update(on bool) Option {
	return func(o *options) { o.update = on }
}

// Assert compares got with the golden file testdata/<name>.golden and
// reports a difference with t.Errorf. With [Update](true) it writes got to
// the file instead. name may contain slashes to use subdirectories, but it
// must be a relative path that stays inside testdata. Golden files are read
// and written through an [os.Root], so a symlink that points outside
// testdata is an error, not a way out.
func Assert(t testing.TB, name string, got []byte, opts ...Option) {
	t.Helper()
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	if err := assert(name, got, o.update); err != nil {
		t.Errorf("golden: %v", err)
	}
}

// Path returns the golden file path used for name.
func Path(name string) string {
	return filepath.Join(Dir, filepath.FromSlash(name)+".golden")
}

func assert(name string, got []byte, update bool) error {
	if name == "" || !filepath.IsLocal(filepath.FromSlash(name)) {
		return fmt.Errorf("invalid name %q: want a relative path inside %s", name, Dir)
	}
	path := Path(name)
	// rel is opened through an os.Root on testdata, so neither ".." nor a
	// symlink can make it reach a file outside testdata.
	rel := filepath.FromSlash(name) + ".golden"
	if update {
		// A file over the limit could never be compared: refuse it rather
		// than replace a usable golden file with it.
		if int64(len(got)) > MaxFileBytes {
			return fmt.Errorf("output for %s is larger than %d bytes; not updating", path, int64(MaxFileBytes))
		}
		if err := os.MkdirAll(Dir, 0o755); err != nil {
			return err
		}
		root, err := os.OpenRoot(Dir)
		if err != nil {
			return err
		}
		defer root.Close()
		if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
			return err
		}
		return root.WriteFile(rel, got, 0o644)
	}
	want, err := readFile(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s does not exist; run the test with -update to create it", path)
	}
	if err != nil {
		return err
	}
	if bytes.Equal(got, want) {
		return nil
	}
	return fmt.Errorf("%s differs from the output (run with -update to accept it):\n%s", path, diff(want, got))
}

// readFile reads rel inside testdata.
func readFile(rel string) ([]byte, error) {
	root, err := os.OpenRoot(Dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tooLarge := fmt.Errorf("%s is larger than %d bytes", filepath.Join(Dir, rel), MaxFileBytes)
	if info, err := f.Stat(); err == nil && info.Size() > MaxFileBytes {
		return nil, tooLarge
	}
	// The limit also holds if the file grows after Stat.
	data, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxFileBytes {
		return nil, tooLarge
	}
	return data, nil
}

// diff describes the first line where want and got differ, with the line
// before it for context.
func diff(want, got []byte) string {
	w := strings.Split(string(want), "\n")
	g := strings.Split(string(got), "\n")
	i := 0
	for i < len(w) && i < len(g) && w[i] == g[i] {
		i++
	}
	var b strings.Builder
	fmt.Fprintf(&b, "first difference at line %d (want %d lines, got %d lines)\n", i+1, len(w), len(g))
	if i > 0 {
		fmt.Fprintf(&b, "    %q\n", w[i-1])
	}
	fmt.Fprintf(&b, "  - want: %s\n", lineAt(w, i))
	fmt.Fprintf(&b, "  + got:  %s", lineAt(g, i))
	return b.String()
}

func lineAt(lines []string, i int) string {
	if i >= len(lines) {
		return "<end of file>"
	}
	return fmt.Sprintf("%q", lines[i])
}
