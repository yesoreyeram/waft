package golden

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// recorder is a testing.TB that records failures instead of failing the
// real test.
type recorder struct {
	testing.TB
	errors []string
}

func (r *recorder) Helper() {}
func (r *recorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// inTempDir runs the test with a fresh working directory.
func inTempDir(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
}

func TestAssert(t *testing.T) {
	tests := []struct {
		name    string
		file    string // content of testdata/out.golden; "" means missing
		got     string
		wantErr string
	}{
		{name: "equal", file: "a\nb\n", got: "a\nb\n"},
		{name: "differs", file: "a\nb\nc\n", got: "a\nB\nc\n", wantErr: `first difference at line 2 (want 4 lines, got 4 lines)`},
		{name: "shorter", file: "a\nb", got: "a", wantErr: `+ got:  <end of file>`},
		{name: "first line", file: "x", got: "y", wantErr: `- want: "x"`},
		{name: "missing", got: "a", wantErr: "does not exist; run the test with -update"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inTempDir(t)
			if tt.file != "" {
				if err := os.MkdirAll("testdata", 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(Path("out"), []byte(tt.file), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			r := &recorder{TB: t}
			Assert(r, "out", []byte(tt.got))
			if tt.wantErr == "" {
				if len(r.errors) != 0 {
					t.Errorf("errors = %q", r.errors)
				}
				return
			}
			if len(r.errors) != 1 || !strings.Contains(r.errors[0], tt.wantErr) {
				t.Errorf("errors = %q, want one containing %q", r.errors, tt.wantErr)
			}
		})
	}
}

func TestAssertUpdate(t *testing.T) {
	inTempDir(t)
	r := &recorder{TB: t}
	Assert(r, "nested/out", []byte("new"), Update(true))
	data, err := os.ReadFile(filepath.Join("testdata", "nested", "out.golden"))
	if err != nil || string(data) != "new" {
		t.Fatalf("golden file = %q, %v", data, err)
	}
	Assert(r, "nested/out", []byte("new"), Update(false))
	Assert(r, "nested/out", []byte("new"))
	Assert(r, "nested/out", []byte("other"))
	if len(r.errors) != 1 || !strings.Contains(r.errors[0], "differs") {
		t.Errorf("errors = %q, want one difference", r.errors)
	}
}

// TestNoPackageVariables guards the rule against global state: the update
// switch belongs to the test binary, not to this package.
func TestNoPackageVariables(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "golden.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range f.Decls {
		if d, ok := decl.(*ast.GenDecl); ok && d.Tok == token.VAR {
			t.Errorf("golden.go declares a package-level variable at %v", d.Pos())
		}
	}
}

func TestAssertUpdateError(t *testing.T) {
	inTempDir(t)
	if err := os.WriteFile("testdata", nil, 0o644); err != nil { // a file, not a directory
		t.Fatal(err)
	}
	if err := assert("out", []byte("x"), true); err == nil {
		t.Error("update under a file succeeded")
	}
	if err := assert("out", []byte("x"), false); err == nil || strings.Contains(err.Error(), "does not exist") {
		t.Errorf("read under a file: %v", err)
	}
}

func TestAssertRejectsBadNames(t *testing.T) {
	for _, name := range []string{"", ".", "../escape", "/abs/path", "a/../../b", "a/../b", "a/./b", "a//b", "a/", "./a", `a\\b`} {
		t.Run(name, func(t *testing.T) {
			if err := assert(name, nil, true); err == nil || !strings.Contains(err.Error(), "invalid name") {
				t.Errorf("assert(%q) = %v", name, err)
			}
		})
	}
}

func TestAssertRejectsSymlinkEscape(t *testing.T) {
	inTempDir(t)
	if err := os.MkdirAll("testdata", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll("outside", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("outside", "out.golden"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "outside"), filepath.Join("testdata", "link")); err != nil {
		t.Skipf("symlinks not supported: %v", err)
	}
	if err := assert("link/out", []byte("secret"), false); err == nil {
		t.Error("read through an escaping symlink succeeded")
	}
	if err := assert("link/out", []byte("overwritten"), true); err == nil {
		t.Error("write through an escaping symlink succeeded")
	}
	if data, _ := os.ReadFile(filepath.Join("outside", "out.golden")); string(data) != "secret" {
		t.Errorf("file outside testdata = %q, want it unchanged", data)
	}
}

func TestAssertBoundsGoldenFileSize(t *testing.T) {
	inTempDir(t)
	if err := os.MkdirAll(Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(Path("big"))
	if err != nil {
		t.Fatal(err)
	}
	// A sparse file larger than the limit: reading it whole would allocate
	// that much.
	if err := f.Truncate(MaxFileBytes + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := assert("big", []byte("x"), false); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("assert = %v, want a size error", err)
	}
}

func TestAssertUpdateRejectsOversizedOutput(t *testing.T) {
	inTempDir(t)
	r := &recorder{TB: t}
	Assert(r, "out", []byte("valid"), Update(true))
	if err := assert("out", make([]byte, MaxFileBytes+1), true); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("assert = %v, want a size error", err)
	}
	if data, err := os.ReadFile(Path("out")); err != nil || string(data) != "valid" {
		t.Errorf("golden file = %q, %v; want it unchanged", data, err)
	}
}

func TestDiffMatchesLineSplit(t *testing.T) {
	cases := []struct{ want, got string }{
		{"", "x"}, {"a\n", "a"}, {"a\nb\n", "a\nb\nc"}, {"same\n", "same\n\n"},
		{"x\ny\nz", "x\nY\nz"}, {"\n\n\n", "\n\n"},
	}
	for _, c := range cases {
		got := diff([]byte(c.want), []byte(c.got))
		w, g := strings.Split(c.want, "\n"), strings.Split(c.got, "\n")
		head := fmt.Sprintf("(want %d lines, got %d lines)", len(w), len(g))
		if !strings.Contains(got, head) {
			t.Errorf("diff(%q, %q) = %q, want it to contain %q", c.want, c.got, got, head)
		}
	}
	if got := diff(nil, []byte("x")); !strings.Contains(got, "first difference at line 1 (want 1 lines, got 1 lines)") {
		t.Errorf("diff(nil, x) = %q", got)
	}
}

func TestDiffBoundsMemoryAndOutput(t *testing.T) {
	want := bytes.Repeat([]byte("\n"), 1<<20)
	got := append(bytes.Clone(want), 'x')
	allocs := testing.AllocsPerRun(3, func() { _ = diff(want, got) })
	if allocs > 50 {
		t.Errorf("diff of 1M lines made %v allocations, want a few", allocs)
	}
	long := bytes.Repeat([]byte("a"), 10_000)
	if d := diff(long, append(bytes.Clone(long), 'b')); len(d) > 2_000 || !strings.Contains(d, "(10000 bytes)") {
		t.Errorf("diff of long lines is %d bytes: %.300q", len(d), d)
	}
}
