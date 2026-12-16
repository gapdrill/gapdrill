// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"fmt"
	"strings"
)

// Cause is what a control run shows about an operation that failed offline.
type Cause string

const (
	// CauseOffline means the operation passed online: it fails only for
	// lack of something the internet provides.
	CauseOffline Cause = "offline"
	// CauseNotOffline means it failed online too, so the network isn't
	// what makes it fail.
	CauseNotOffline Cause = "notOffline"
	// CauseUnknown means the control didn't run it to a result.
	CauseUnknown Cause = "unknown"
)

// Control is an online control run's verdict on the operations that failed
// offline. The control runs the same drill on a fresh cluster that can reach
// the internet, with the bundle registry still first, so the network is the
// one thing that differs: differential testing (W. M. McKeeman, Digital
// Technical Journal 10(1), 1998).
type Control struct {
	// Report is the control run's report.json, relative to this report's
	// directory.
	Report  string  `json:"report"`
	Verdict Verdict `json:"verdict"`
	Error   string  `json:"error,omitempty"`
	// Operations lists the operations that failed offline, in order.
	Operations []ControlOperation `json:"operations"`
}

// ControlOperation is one operation that failed offline and how it did
// online.
type ControlOperation struct {
	Name string `json:"name"`
	// Online is the operation's status in the control run; empty if the
	// control didn't reach it.
	Online Status `json:"online,omitempty"`
	Cause  Cause  `json:"cause"`
}

// CompareControl classifies each operation that failed offline by how it did
// in the online control run. Operations pair up by name and occurrence, as
// a declared operation and an expanded CronJob can share a name.
func CompareControl(offline, online *Report, path string) *Control {
	c := &Control{Report: path, Verdict: online.Verdict, Error: online.Error, Operations: []ControlOperation{}}
	byName := map[string][]Operation{}
	for _, op := range online.Operations {
		byName[op.Name] = append(byName[op.Name], op)
	}
	seen := map[string]int{}
	for _, op := range offline.Operations {
		k := seen[op.Name]
		seen[op.Name]++
		if op.Status != StatusFailed {
			continue
		}
		co := ControlOperation{Name: op.Name, Cause: CauseUnknown}
		if ops := byName[op.Name]; k < len(ops) {
			co.Online = ops[k].Status
			switch co.Online {
			case StatusPassed:
				co.Cause = CauseOffline
			case StatusFailed:
				co.Cause = CauseNotOffline
			}
		}
		c.Operations = append(c.Operations, co)
	}
	return c
}

// Count returns how many operations have the cause.
func (c *Control) Count(cause Cause) int {
	n := 0
	for _, op := range c.Operations {
		if op.Cause == cause {
			n++
		}
	}
	return n
}

// Summary sums the control up in a line or two for the terminal.
func (c *Control) Summary() string {
	if c.Verdict == Errored {
		return fmt.Sprintf("The online control run couldn't run (%s), so the failures aren't classified.", c.Error)
	}
	var parts []string
	if names := c.names(CauseOffline); len(names) > 0 {
		parts = append(parts, fmt.Sprintf("%s %s only offline", andList(names), verb(len(names), "fails", "fail")))
	}
	if names := c.names(CauseNotOffline); len(names) > 0 {
		parts = append(parts, fmt.Sprintf("%s %s online too, so the network isn't the cause", andList(names), verb(len(names), "fails", "fail")))
	}
	if names := c.names(CauseUnknown); len(names) > 0 {
		parts = append(parts, fmt.Sprintf("the control didn't run %s", andList(names)))
	}
	if len(parts) == 0 {
		return ""
	}
	return "Online control run: " + strings.Join(parts, "; ") + "."
}

func (c *Control) names(cause Cause) []string {
	var out []string
	for _, op := range c.Operations {
		if op.Cause == cause {
			out = append(out, op.Name)
		}
	}
	return out
}

func (c *Control) markdown(b *strings.Builder) {
	p := func(format string, args ...any) { fmt.Fprintf(b, format, args...) }
	p("## Online control run\n\n")
	p("The same drill ran on a fresh cluster that could reach the internet, to tell offline failures from others ([report](%s)).\n\n", c.Report)
	if c.Verdict == Errored {
		p("The control run couldn't run: %s\n\n", c.Error)
		return
	}
	p("| Operation | Online | Cause |\n|---|---|---|\n")
	for _, op := range c.Operations {
		online := statusLabel(op.Online)
		if op.Online == "" {
			online = "didn't run"
		}
		p("| %s | %s | %s |\n", cell(op.Name), online, causeLabel(op.Cause))
	}
	p("\n")
}

func causeLabel(c Cause) string {
	switch c {
	case CauseOffline:
		return "Fails only offline"
	case CauseNotOffline:
		return "Fails online too: not an offline problem"
	default:
		return "Unknown"
	}
}

// andList joins names as "a", "a and b" or "a, b and c".
func andList(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

func verb(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
