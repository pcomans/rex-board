// Package run starts the external programs rex-board drives (rex, git, gh,
// lsof, ps).
package run

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// Output runs cmd and returns its stdout. Its stderr goes wherever cmd says:
// nowhere, unless it's set. ok is false if it couldn't start or exited
// non-zero.
func Output(cmd *exec.Cmd) (out []byte, ok bool) {
	out, err := cmd.Output()
	return out, err == nil
}

// Shown runs cmd on our stdout and stderr.
func Shown(cmd *exec.Cmd) bool {
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run() == nil
}

// Trim drops trailing newlines, as $(...) does.
func Trim(b []byte) string { return strings.TrimRight(string(b), "\n") }

// Detach runs a command in its own session, with stdio on /dev/null, so
// closing the popup (which can kill the popup's whole process group)
// doesn't take it down.
func Detach(name string, args ...string) {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if cmd.Start() == nil {
		go cmd.Wait() // reap it, so a long-running caller collects no zombies
	}
}
