//go:build windows

package remoteconnect

import (
	"os"
	"os/exec"
)

func attachedSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}

func attachedExitCode(exitErr *exec.ExitError) int {
	code := exitErr.ExitCode()
	if uint32(code) == 0xC000013A {
		return 130
	}
	if code < 0 {
		return 1
	}
	return code
}
