// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package lockdown

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// A probe fetches a URL with curl, on a node or inside a pod's network
// namespace, and reports whether a TCP connection to it was made. Only a
// connection that curl positively failed to make counts as unreachable: a
// probe that couldn't run proves nothing, and must never pass for isolation.

const probeMarker = "gapdrill-probe-exit="

// probeCommand runs curl, inside netns when it isn't empty, and prints the
// time curl took to connect (0 when it never connected) followed by curl's
// exit code. The shell always exits 0, so the exit code arrives intact.
func probeCommand(netns, url string) []string {
	curl := []string{"curl", "--silent", "--show-error", "--output", "/dev/null", "--write-out", "%{time_connect}", "--max-time", "5", url}
	if netns != "" {
		curl = append([]string{"nsenter", "--net=" + netns, "--"}, curl...)
	}
	return append([]string{"sh", "-c", `"$@"; rc=$?; echo; echo "` + probeMarker + `$rc"`, "sh"}, curl...)
}

// parseProbe reads probeCommand's output. It returns whether the probe
// connected; an error means the probe's result can't be trusted either way.
func parseProbe(out string) (reachable bool, err error) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	code, ok := strings.CutPrefix(last, probeMarker)
	if !ok {
		return false, fmt.Errorf("probe printed no exit code: %q", out)
	}
	exit, err := strconv.Atoi(code)
	if err != nil {
		return false, fmt.Errorf("probe printed exit code %q", code)
	}
	connected := false
	if len(lines) > 1 {
		if t, err := strconv.ParseFloat(strings.TrimSpace(lines[len(lines)-2]), 64); err == nil {
			connected = t > 0
		}
	}
	switch {
	case exit == 0 || connected:
		// A TLS failure or an error response after connecting still means the
		// network path to the probe URL is open.
		return true, nil
	case exit == 7 || exit == 28:
		// curl couldn't connect (7), or timed out before connecting (28).
		return false, nil
	default:
		return false, fmt.Errorf("probe failed without testing the connection (exit code %d)", exit)
	}
}

// Reachable reports whether node can connect to url. An error means the
// probe couldn't run, so the result proves nothing either way.
func Reachable(ctx context.Context, x Execer, node, url string) (bool, error) {
	return probe(ctx, x, node, "", url)
}

// PodReachable reports whether url can be reached from pod's network
// namespace on node: the path a workload's connection takes, through the
// node's FORWARD chain.
func PodReachable(ctx context.Context, x Execer, node string, pod PodNetwork, url string) (bool, error) {
	return probe(ctx, x, node, pod.NetNS, url)
}

func probe(ctx context.Context, x Execer, node, netns, url string) (bool, error) {
	out, err := x.Exec(ctx, node, probeCommand(netns, url)...)
	if err != nil {
		return false, err
	}
	return parseProbe(out)
}

// PodNetwork is the network namespace of a running pod on a node.
type PodNetwork struct {
	// Pod is namespace/name.
	Pod   string
	NetNS string
}

// FindPodNetwork returns the network namespace of a ready pod on node that
// uses the pod network, not the node's. The cluster's own pods are tried
// first, since they exist before the release is installed.
func FindPodNetwork(ctx context.Context, x Execer, node string) (PodNetwork, error) {
	out, err := x.Exec(ctx, node, "crictl", "pods", "--state", "ready", "--output", "json")
	if err != nil {
		return PodNetwork{}, err
	}
	sandboxes, err := parseSandboxes(out)
	if err != nil {
		return PodNetwork{}, err
	}
	for _, s := range sandboxes {
		out, err := x.Exec(ctx, node, "crictl", "inspectp", "--output", "json", s.id)
		if err != nil {
			continue // the pod may have gone since it was listed
		}
		netns, err := parseSandboxNetwork(out)
		if err != nil || netns == "" {
			continue
		}
		return PodNetwork{Pod: s.pod, NetNS: netns}, nil
	}
	return PodNetwork{}, errors.New("no ready pod on the pod network")
}

type sandbox struct{ id, pod string }

// parseSandboxes reads `crictl pods --output json`, putting kube-system's
// pods first and otherwise keeping a stable order.
func parseSandboxes(out string) ([]sandbox, error) {
	var list struct {
		Items []struct {
			ID       string `json:"id"`
			Metadata struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, fmt.Errorf("read crictl pods: %w", err)
	}
	var out2 []sandbox
	for _, it := range list.Items {
		if it.ID != "" {
			out2 = append(out2, sandbox{id: it.ID, pod: it.Metadata.Namespace + "/" + it.Metadata.Name})
		}
	}
	sort.SliceStable(out2, func(i, j int) bool {
		si := strings.HasPrefix(out2[i].pod, "kube-system/")
		sj := strings.HasPrefix(out2[j].pod, "kube-system/")
		if si != sj {
			return si
		}
		return out2[i].pod < out2[j].pod
	})
	return out2, nil
}

// parseSandboxNetwork reads `crictl inspectp --output json` and returns the
// pod's network namespace path, or "" for a pod on the node's network.
func parseSandboxNetwork(out string) (string, error) {
	var s struct {
		Status struct {
			Linux struct {
				Namespaces struct {
					Options struct {
						Network string `json:"network"`
					} `json:"options"`
				} `json:"namespaces"`
			} `json:"linux"`
		} `json:"status"`
		Info struct {
			RuntimeSpec struct {
				Linux struct {
					Namespaces []struct {
						Type string `json:"type"`
						Path string `json:"path"`
					} `json:"namespaces"`
				} `json:"linux"`
			} `json:"runtimeSpec"`
		} `json:"info"`
	}
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		return "", fmt.Errorf("read crictl inspectp: %w", err)
	}
	if s.Status.Linux.Namespaces.Options.Network != "POD" {
		return "", nil // hostNetwork: its traffic isn't pod traffic
	}
	for _, ns := range s.Info.RuntimeSpec.Linux.Namespaces {
		if ns.Type == "network" && strings.HasPrefix(ns.Path, "/") {
			return ns.Path, nil
		}
	}
	return "", nil
}
