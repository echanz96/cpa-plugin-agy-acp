package main

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"time"
)

// acpCmd wraps an exec.Cmd so the ACP client can start/kill it.
type acpCmd struct {
	cmd *exec.Cmd
}

func (c *acpCmd) kill() {
	if c == nil || c.cmd == nil || c.cmd.Process == nil {
		return
	}
	_ = c.cmd.Process.Kill()
	_, _ = c.cmd.Process.Wait()
}

// startLoginProc launches `agy acp --login --gemini-dir <dir>` and returns a
// handle carrying stdin/stdout/cmd for the interactive auth-code flow.
func startLoginProc(name, dir string) (*acpProc, error) {
	bin := os.Getenv("AGY_BIN")
	if bin == "" {
		bin = "agy"
	}
	args := []string{"acp", "--login", "--gemini-dir", dir}
	if os.Getenv("AGY_DISABLE_TELEMETRY") == "1" {
		args = append(args, "--disable-telemetry")
	}
	cmd := exec.Command(bin, args...)
	cmd.Stderr = io.Discard
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &acpProc{cmd: &acpCmd{cmd: cmd}, stdin: stdin, stdout: stdout}, nil
}

// startACP launches `agy acp` for the given account and returns a connected
// JSON-RPC client. The account maps to a --gemini-dir (see geminiDir); the
// default account uses agy's own default (~/.gemini).
//
// The agy binary is located via $AGY_BIN, then PATH.
func startACP(account string) (*acpProc, error) {
	bin := os.Getenv("AGY_BIN")
	if bin == "" {
		bin = "agy"
	}
	args := []string{"acp"}
	if dir := geminiDir(account); dir != "" {
		args = append(args, "--gemini-dir", dir)
	}
	if os.Getenv("AGY_DISABLE_TELEMETRY") == "1" {
		args = append(args, "--disable-telemetry")
	}

	cmd := exec.Command(bin, args...)
	cmd.Stderr = io.Discard

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	p := &acpProc{
		cmd:   &acpCmd{cmd: cmd},
		stdin: stdin,
		lines: bufio.NewReaderSize(stdout, 1<<20),
	}
	// Give the process a moment to set up its stdio before the first call.
	time.Sleep(50 * time.Millisecond)
	return p, nil
}
