package golden_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/yesoreyeram/waft/testkit/golden"
)

// tb stands in for the *testing.T a real test receives.
type tb struct{ testing.TB }

func (tb) Helper()                           {}
func (tb) Errorf(format string, args ...any) { fmt.Printf(format+"\n", args...) }

func ExampleAssert() {
	// A real test passes its *testing.T. Here the golden file is created
	// in a temporary directory first, as -update would.
	dir, _ := os.MkdirTemp("", "golden")
	defer os.RemoveAll(dir)
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	os.Chdir(dir)

	golden.Update = true
	golden.Assert(tb{}, "report", []byte("total: 3\n"))
	golden.Update = false

	golden.Assert(tb{}, "report", []byte("total: 3\n")) // matches: no output
	golden.Assert(tb{}, "report", []byte("total: 4\n"))
	// Output:
	// golden: testdata/report.golden differs from the output (run with -update to accept it):
	// first difference at line 1 (want 2 lines, got 2 lines)
	//   - want: "total: 3"
	//   + got:  "total: 4"
}
