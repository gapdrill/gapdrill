// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !unix

package check

import "os/exec"

// killGroup leaves the command as it is: exec.CommandContext kills the
// command, and WaitDelay bounds the wait for the programs it started.
func killGroup(*exec.Cmd) {}
