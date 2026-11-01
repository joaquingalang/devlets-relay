package schedule

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

// TestHelperEcho is not a test: RunInput re-runs the test binary with it to
// get a child that echoes its stdin.
func TestHelperEcho(t *testing.T) {
	if os.Getenv("DEVLETS_SCHEDULE_HELPER") != "1" {
		return
	}
	b, _ := io.ReadAll(os.Stdin)
	fmt.Print("got:" + string(b))
	os.Exit(0)
}

func TestRunInputPassesStdin(t *testing.T) {
	t.Setenv("DEVLETS_SCHEDULE_HELPER", "1")
	out, err := RunInput([]byte("hello\n"), os.Args[0], "-test.run=^TestHelperEcho$")
	if err != nil {
		t.Fatalf("RunInput: %v: %s", err, out)
	}
	if !strings.Contains(string(out), "got:hello\n") {
		t.Fatalf("output = %q", out)
	}
}
