// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Markdown renders the report for people: a summary table, then the details
// of every operation with findings or errors.
func (r *Report) Markdown() string {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }

	p("# gapdrill: %s\n\n", r.Drill)
	label, detail := r.Outcome()
	p("**%s:** %s\n\n", label, detail)
	p("gapdrill %s · %s · %s", r.GapdrillVersion, r.Environment.NodeImage, r.Environment.Platform)
	if r.Environment.Helm != "" {
		p(" · Helm %s", r.Environment.Helm)
	}
	p(" · %d bundle image%s\n\n", len(r.Bundle.Images), plural(len(r.Bundle.Images)))

	if r.Bundle.ArchiveDigest != "" {
		format := r.Bundle.ArchiveFormat
		if format == "" || format == "OCI archive" {
			format = "OCI image archive" // reports from before the field
		}
		p("%s `%s`\n\n", format, r.Bundle.ArchiveDigest)
	}
	if len(r.Operations) > 0 {
		p("| Operation | Result | Time | Why |\n|---|---|---|---|\n")
		for _, op := range r.Operations {
			p("| %s | %s | %s | %s |\n", cell(op.Name), statusLabel(op.Status), seconds(op.DurationSeconds), cell(op.Summary))
		}
		p("\n")
	}

	for _, op := range r.Operations {
		if op.Status == StatusSkipped || (op.Status == StatusPassed && len(op.Findings) == 0) {
			continue
		}
		p("## %s: %s\n\n", op.Name, op.Status)
		if op.Summary != "" {
			p("%s\n\n", op.Summary)
		}
		writeFindings(&b, op.Findings)
		if op.Error != "" && op.Error != op.Summary {
			p("Error: `%s`\n\n", strings.ReplaceAll(op.Error, "`", "'"))
		}
		if out := strings.TrimRight(op.Output, "\n"); out != "" {
			p("<details><summary>%s output</summary>\n\n```text\n%s\n```\n\n</details>\n\n", op.Type, out)
		}
	}

	if len(r.Unattributed) > 0 {
		p("## Outside any operation\n\n")
		writeFindings(&b, r.Unattributed)
	}

	if len(r.Bundle.NotPulled) > 0 {
		p("## Bundle images not pulled\n\n")
		p("No node pulled these images during the drill. Operations this drill didn't run may need them; if nothing does, the bundle can do without them.\n\n")
		for _, img := range r.Bundle.NotPulled {
			p("- `%s`\n", img)
		}
		p("\n")
	}

	if len(r.Learned) > 0 {
		p("## Images the release pulled\n\n")
		p("This was a learn run, so nodes pulled images the bundle lacked from their own registries. `images.learned.txt` has this list, ready to use as the bundle's image list.\n\n")
		for _, img := range r.Learned {
			if img.InBundle {
				p("- `%s`\n", img.Image)
			} else {
				p("- `%s` (not in the bundle)\n", img.Image)
			}
		}
		p("\n")
	}

	if r.ChartImages != nil {
		r.ChartImages.markdown(&b)
	}
	if r.Control != nil {
		r.Control.markdown(&b)
	}
	if r.OfflineLifetime != nil {
		r.OfflineLifetime.markdown(&b)
	}
	if len(r.Isolation.AllowedHosts) > 0 && !r.Isolation.Online {
		writeAllowedHosts(&b, r.Isolation.AllowedHosts)
	}

	if r.Isolation.Online {
		p("## Online control run\n\n")
		p("- Nothing was cut off: the nodes and pods could reach the internet, and names resolved as usual.\n")
		p("- Every pull asked the bundle registry first; images the bundle lacked came from their own registries.\n")
		return b.String()
	}
	p("## How the cluster was isolated\n\n")
	reach, names := "the cluster and the bundle registry", "- Names outside the cluster got NXDOMAIN from CoreDNS.\n"
	if len(r.Isolation.AllowedHosts) > 0 {
		reach = "the cluster, the bundle registry and the allowed hosts"
	}
	if slices.ContainsFunc(r.Isolation.AllowedHosts, AllowedHost.IsName) {
		names = "- Names outside the cluster got NXDOMAIN from CoreDNS, except the allowed names, which resolved to the addresses they had when the drill began.\n"
	}
	if r.Isolation.Learn {
		p("- Learn run: pods could reach only %s (iptables and ip6tables rules inside each node), but the nodes stayed online.\n", reach)
		p("%s", names)
		p("- Every pull asked the bundle registry first; images the bundle lacked came from their own registries.\n")
		p("- The node probe doesn't apply to a learn run: the nodes are online by design.\n")
	} else {
		p("- Nodes and pods could reach only %s (iptables and ip6tables rules inside each node).\n", reach)
		p("%s", names)
		if o := r.Isolation.RegistryOverride; o != nil {
			p("- Registry override: no registry mirrors. The bundle's images were served only as `%s/…`, and pulls by any other registry's name failed.\n", o.Registry)
			if len(o.Set) > 0 {
				p("- Values set: `%s`.\n", strings.Join(o.Set, "`, `"))
			}
			if len(o.Joined) > 0 {
				p("- Left out, because the charts join them to a registry value: `%s`.\n", strings.Join(o.Joined, "`, `"))
			}
		} else {
			p("- Every registry, including ones not in the bundle, was served by the bundle registry, with no upstream fallback.\n")
		}
	}
	switch {
	case r.Isolation.Learn:
	case r.Isolation.Verified && r.Isolation.ReachableBefore:
		p("- Verified: %s was reachable from the node before isolation and unreachable after.\n", r.Isolation.ProbeURL)
	case r.Isolation.Verified:
		p("- %s was unreachable after isolation, but also before it, so the probe proves less than usual: the host may be offline.\n", r.Isolation.ProbeURL)
	default:
		p("- Isolation was not verified.\n")
	}
	pods := strings.Join(r.Isolation.ProbePods, "`, `")
	switch {
	case r.Isolation.PodVerified && r.Isolation.PodReachableBefore:
		p("- Verified from the pod network: %s was reachable from pod `%s` before isolation and unreachable after.\n", r.Isolation.ProbeURL, pods)
	case r.Isolation.PodVerified:
		p("- %s was unreachable from pod `%s` after isolation, but also before it, so the pod probe proves less than usual.\n", r.Isolation.ProbeURL, pods)
	default:
		p("- Pod egress was not verified by a probe.\n")
	}
	if r.Isolation.RejectedPackets > 0 {
		p("- %d outbound packet%s rejected during the drill.\n", r.Isolation.RejectedPackets, pluralWas(r.Isolation.RejectedPackets))
	}
	for _, w := range r.Isolation.Warnings {
		p("- Warning: %s\n", w)
	}
	return b.String()
}

// Outcome describes what the operations demonstrated for human-facing summaries.
func (r *Report) Outcome() (label, detail string) {
	n := r.RanCount()
	switch r.Verdict {
	case Passed:
		label = "✓ Passed"
		switch n {
		case 0:
			label, detail = "No operations ran", "Offline behavior was not exercised."
		case 1:
			detail = "the operation passed."
		default:
			detail = fmt.Sprintf("all %d operations passed.", n)
		}
	case Failed:
		label = "✗ Failed"
		detail = fmt.Sprintf("%d of %d operation%s failed.", r.FailedCount(), n, plural(n))
	default:
		return "⚠ The drill couldn't run", r.Error
	}
	if r.Isolation.Learn {
		label = "Learn run · " + label
		detail += " Nodes could pull images from upstream registries."
	}
	if r.Isolation.Online {
		label = "Online control run · " + label
		detail += " The cluster could reach the internet."
	}
	if o := r.Isolation.RegistryOverride; o != nil {
		label = "Registry override · " + label
		detail += " Images were served only as " + o.Registry + "/…."
	}
	if a := len(r.Isolation.AllowedHosts); a > 0 && !r.Isolation.Online {
		label = "Allow-list · " + label
		detail += fmt.Sprintf(" %d allow-list entr%s let through.", a, pluralEntries(a))
	}
	if skipped := len(r.Operations) - n; skipped > 0 {
		detail += fmt.Sprintf(" %d skipped.", skipped)
	}
	return label, detail
}

// writeFindings lists the evidence compactly: what, who, where. The full
// sentence is already the operation's summary (and is in report.json).
func writeFindings(b *strings.Builder, fs []Finding) {
	for _, f := range fs {
		var what string
		switch f.Kind {
		case NetworkLookup:
			what = fmt.Sprintf("**Blocked lookup** `%s`", f.Host)
		case MissingImage:
			what = fmt.Sprintf("**Missing image** `%s`", f.Image)
		case NotOverridden:
			what = fmt.Sprintf("**Not overridden** `%s`", f.Image)
		case ImagePullFailed:
			what = fmt.Sprintf("**Pull failed** `%s`: %s", f.Image, f.Message)
		case ContainerFailed:
			what = fmt.Sprintf("**Container failed** `%s` exited with code %d", f.Container, f.ExitCode)
		default:
			what = f.Message
		}
		parts := []string{what}
		if f.Pod != nil {
			parts = append(parts, f.Pod.Owner, fmt.Sprintf("pod `%s/%s`", f.Pod.Namespace, f.Pod.Name))
		}
		if f.Kind == NetworkLookup && f.Count > 1 {
			parts = append(parts, fmt.Sprintf("%d queries", f.Count))
		}
		fmt.Fprintf(b, "- %s\n", strings.Join(parts, " · "))
		if f.Fix != "" {
			fmt.Fprintf(b, "  - **Fix:** %s\n", f.Fix)
		}
		if len(f.Logs) > 0 {
			b.WriteString("\n  ```text\n")
			for _, l := range f.Logs {
				fmt.Fprintf(b, "  %s\n", l)
			}
			b.WriteString("  ```\n")
		}
	}
	b.WriteString("\n")
}

func statusLabel(s Status) string {
	switch s {
	case StatusPassed:
		return "✓ passed"
	case StatusSkipped:
		return "– skipped"
	}
	return "✗ failed"
}

// seconds formats whole seconds as "34s", "1m" or "1m5s".
func seconds(s float64) string {
	d := time.Duration(s) * time.Second
	if d < time.Minute {
		return d.String()
	}
	out := d.Truncate(time.Minute).String()
	out = strings.TrimSuffix(out, "0s")
	if rest := d % time.Minute; rest > 0 {
		out += rest.String()
	}
	return out
}

func cell(s string) string {
	return strings.ReplaceAll(strings.Join(strings.Fields(s), " "), "|", `\|`)
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func pluralWas(n int64) string {
	if n == 1 {
		return " was"
	}
	return "s were"
}

func pluralEntries(n int) string {
	if n == 1 {
		return "y was"
	}
	return "ies were"
}

// writeAllowedHosts lists an allow-list drill's allow-list with the
// workloads that used each name.
func writeAllowedHosts(b *strings.Builder, hosts []AllowedHost) {
	p := func(format string, args ...any) { fmt.Fprintf(b, format, args...) }
	p("## Allowed hosts\n\n")
	p("The drill let these through, the way a site's allow-list does. Every other outside name got NXDOMAIN, and every other address was rejected.\n\n")
	p("| Allowed | Addresses | Looked up by |\n|---|---|---|\n")
	var unused []string
	for _, h := range hosts {
		var by string
		switch {
		case !h.IsName():
			by = "– (addresses need no lookup)"
		case len(h.LookedUpBy) == 0:
			by = "nothing, during the drill"
			unused = append(unused, "`"+h.Entry()+"`")
		default:
			parts := make([]string, len(h.LookedUpBy))
			for i, l := range h.LookedUpBy {
				parts[i] = fmt.Sprintf("%s (%d)", l.Workload, l.Count)
			}
			by = strings.Join(parts, ", ")
		}
		p("| `%s` | %s | %s |\n", h.Entry(), cell(strings.Join(h.Addresses, ", ")), cell(by))
	}
	p("\n")
	if len(unused) > 0 {
		p("Nothing looked up %s during the drill. Operations this drill didn't run may need %s; if nothing does, the allow-list can do without %s.\n\n",
			joinAnd(unused), pronoun(len(unused), "it", "them"), pronoun(len(unused), "it", "them"))
	}
}

func pronoun(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// joinAnd joins items as "a", "a and b" or "a, b and c".
func joinAnd(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}
