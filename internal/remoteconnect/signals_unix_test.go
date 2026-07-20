//go:build !windows

package remoteconnect

import (
	"errors"
	"os/exec"
	"testing"
)

func TestAttachedExitCodePreservesSignalSemantics(t *testing.T) {
	err := exec.Command("sh", "-c", "kill -TERM $$").Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("expected signal exit error, got %v", err)
	}
	if code := attachedExitCode(exitErr); code != 143 {
		t.Fatalf("signal exit code = %d, want 143", code)
	}
}
