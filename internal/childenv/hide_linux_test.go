package childenv

import (
	"fmt"
	"os"
	"os/exec"
	"testing"
)

func TestAChildCannotReadOurEnvironment(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read every process")
	}
	read := func() error {
		return exec.CommandContext(t.Context(), "cat", fmt.Sprintf("/proc/%d/environ", os.Getpid())).Run() //nolint:gosec // our own process id
	}
	if err := read(); err != nil {
		t.Skipf("this system hides it already: %v", err)
	}
	if err := HideOwn(); err != nil {
		t.Fatal(err)
	}
	if read() == nil {
		t.Error("a child can still read our environment")
	}
	if _, err := os.Executable(); err != nil {
		t.Errorf("we can't find our own program any more: %v", err)
	}
}
