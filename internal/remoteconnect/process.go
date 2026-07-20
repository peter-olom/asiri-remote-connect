package remoteconnect

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"time"
)

type commandResult struct {
	stdout string
	stderr string
	code   int
}

var (
	runCommand = executeCommand
	lookPath   = exec.LookPath
)

func executeCommand(command []string, input string, check bool) (commandResult, error) {
	if len(command) == 0 {
		return commandResult{}, newError("Could not run an empty command")
	}
	cmd := exec.Command(command[0], command[1:]...)
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	result := commandResult{stdout: stdout.String(), stderr: stderr.String()}
	if err == nil {
		return result, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		result.code = exitErr.ExitCode()
		if !check {
			return result, nil
		}
		detail := strings.TrimSpace(result.stderr)
		if detail == "" {
			detail = strings.TrimSpace(result.stdout)
		}
		if detail == "" {
			detail = "command failed"
		}
		return result, newError("%s failed: %s", command[0], detail)
	}
	return result, newError("Could not run %s: %v", command[0], err)
}

func runAttached(command []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if len(command) == 0 {
		return 1, newError("Could not run an empty command")
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return 1, newError("Could not run %s: %v", command[0], err)
	}

	signalChannel := make(chan os.Signal, 1)
	done := make(chan struct{})
	signal.Notify(signalChannel, attachedSignals()...)
	go func() {
		select {
		case received := <-signalChannel:
			_ = cmd.Process.Signal(received)
			timer := time.NewTimer(10 * time.Second)
			defer timer.Stop()
			select {
			case <-done:
			case <-timer.C:
				_ = cmd.Process.Kill()
			}
		case <-done:
		}
	}()

	err := cmd.Wait()
	close(done)
	signal.Stop(signalChannel)
	if err == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return attachedExitCode(exitErr), nil
	}
	return 1, newError("Could not run %s: %v", command[0], err)
}

func requireTool(name string) (string, error) {
	path, err := lookPath(name)
	if err != nil {
		return "", newError("Required command is not installed: %s", name)
	}
	return path, nil
}

func executablePath() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", newError("Could not locate the Remote Connect executable: %v", err)
	}
	return path, nil
}

type remoteConnectError struct {
	message string
}

func (e *remoteConnectError) Error() string { return e.message }

func newError(format string, args ...any) error {
	return &remoteConnectError{message: fmt.Sprintf(format, args...)}
}
