// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package check

import (
	"os/exec"
	"syscall"
)

// killGroup runs the command in a process group of its own and, when its
// context ends, kills the group: the command and every program it started.
func killGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
