// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package lockdown

import (
	"context"
	"strings"
	"testing"
)

func TestProbeCommand(t *testing.T) {
	const wrapper = `sh -c "$@"; rc=$?; echo; echo "gapdrill-probe-exit=$rc" sh `
	curl := "curl --silent --show-error --output /dev/null --write-out %{time_connect} --max-time 5 https://1.1.1.1"
	if got, want := strings.Join(probeCommand("", "https://1.1.1.1"), " "), wrapper+curl; got != want {
		t.Errorf("node probe:\n got %s\nwant %s", got, want)
	}
	netns := "/var/run/netns/cni-1"
	if got, want := strings.Join(probeCommand(netns, "https://1.1.1.1"), " "), wrapper+"nsenter --net="+netns+" -- "+curl; got != want {
		t.Errorf("pod probe:\n got %s\nwant %s", got, want)
	}
}

func TestParseProbe(t *testing.T) {
	for _, tc := range []struct {
		name, out string
		reachable bool
		err       string
	}{
		// Output as recorded on a kind v1.37.0 node.
		{name: "fetched", out: "0.008518\ngapdrill-probe-exit=0\n", reachable: true},
		{name: "connection refused or reset", out: "0.000000\ngapdrill-probe-exit=7\n"},
		{name: "timed out before connecting", out: "0.000000\ngapdrill-probe-exit=28\n"},
		// Connected, then TLS failed: the path out is open.
		{name: "TLS error after connecting", out: "0.011072\ngapdrill-probe-exit=35\n", reachable: true},
		{name: "timed out after connecting", out: "0.500000\ngapdrill-probe-exit=28\n", reachable: true},
		// nsenter couldn't enter the namespace: curl never ran.
		{name: "nsenter failed", out: "\ngapdrill-probe-exit=1\n", err: "exit code 1"},
		{name: "curl missing", out: "\ngapdrill-probe-exit=127\n", err: "exit code 127"},
		{name: "name didn't resolve", out: "0.000000\ngapdrill-probe-exit=6\n", err: "exit code 6"},
		{name: "no marker", out: "0.000000\n", err: "no exit code"},
		{name: "empty", out: "", err: "no exit code"},
		{name: "garbled code", out: "gapdrill-probe-exit=x\n", err: "exit code"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reachable, err := parseProbe(tc.out)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("got reachable=%v, err %v; want an error with %q", reachable, err, tc.err)
				}
				if reachable {
					t.Fatal("a probe that couldn't run must not report reachable either")
				}
				return
			}
			if err != nil || reachable != tc.reachable {
				t.Fatalf("got reachable=%v, err %v; want reachable=%v", reachable, err, tc.reachable)
			}
		})
	}
}

func TestReachableFailsWhenTheProbeCantRun(t *testing.T) {
	node := &fakeNode{fail: func(string) bool { return true }}
	if _, err := Reachable(context.Background(), node, "n1", "https://1.1.1.1"); err == nil {
		t.Fatal("an exec failure must not read as unreachable")
	}
}

// Output shapes as recorded with crictl 1.36 on a kind v1.37.0 node, trimmed
// to the fields gapdrill reads.
const (
	crictlPods = `{"items": [
  {"id": "d1", "metadata": {"name": "app-0", "namespace": "default"}, "state": "SANDBOX_READY"},
  {"id": "k3", "metadata": {"name": "kube-proxy-q", "namespace": "kube-system"}, "state": "SANDBOX_READY"},
  {"id": "k2", "metadata": {"name": "coredns-a", "namespace": "kube-system"}, "state": "SANDBOX_READY"},
  {"id": "k1", "metadata": {"name": "coredns-0", "namespace": "kube-system"}, "state": "SANDBOX_READY"}
]}`
	hostNetwork = `{"status": {"linux": {"namespaces": {"options": {"network": "NODE"}}}},
  "info": {"runtimeSpec": {"linux": {"namespaces": [{"type": "pid"}, {"type": "ipc"}, {"type": "mount"}]}}}}`
	// Not seen on kind, but a runtime could record the node's namespace for a
	// host-network pod. Probing it would test the node's path, not a pod's.
	hostNetworkWithPath = `{"status": {"linux": {"namespaces": {"options": {"network": "NODE"}}}},
  "info": {"runtimeSpec": {"linux": {"namespaces": [{"type": "network", "path": "/proc/1/ns/net"}]}}}}`
	podNetwork = `{"status": {"linux": {"namespaces": {"options": {"network": "POD", "pid": "CONTAINER"}}}},
  "info": {"runtimeSpec": {"linux": {"namespaces": [{"type": "pid"}, {"type": "ipc"},
    {"type": "network", "path": "/var/run/netns/cni-72f3a665"}]}}}}`
)

func TestFindPodNetwork(t *testing.T) {
	const list = "crictl pods --state ready --output json"
	inspect := func(id string) string { return "crictl inspectp --output json " + id }
	for _, tc := range []struct {
		name    string
		out     map[string]string
		gone    string // a sandbox that disappeared after it was listed
		want    PodNetwork
		wantErr bool
	}{
		{
			name: "first system pod on the pod network",
			out:  map[string]string{list: crictlPods, inspect("k1"): podNetwork, inspect("k2"): podNetwork, inspect("d1"): podNetwork},
			want: PodNetwork{Pod: "kube-system/coredns-0", NetNS: "/var/run/netns/cni-72f3a665"},
		},
		{
			name: "skips host-network pods and pods that are gone",
			out:  map[string]string{list: crictlPods, inspect("k2"): hostNetworkWithPath, inspect("k3"): hostNetwork, inspect("d1"): podNetwork},
			gone: inspect("k1"),
			want: PodNetwork{Pod: "default/app-0", NetNS: "/var/run/netns/cni-72f3a665"},
		},
		{
			name:    "only host-network pods",
			out:     map[string]string{list: crictlPods, inspect("k1"): hostNetwork, inspect("k2"): hostNetwork, inspect("k3"): hostNetwork, inspect("d1"): hostNetwork},
			wantErr: true,
		},
		{name: "no pods yet", out: map[string]string{list: `{"items": []}`}, wantErr: true},
		{name: "unreadable list", out: map[string]string{list: "not json"}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := &fakeNode{out: tc.out, fail: func(cmd string) bool { return cmd == tc.gone }}
			got, err := FindPodNetwork(context.Background(), node, "n1")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("got %+v, want an error", got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

func TestPodReachableEntersThePodNetwork(t *testing.T) {
	pod := PodNetwork{Pod: "kube-system/coredns-0", NetNS: "/var/run/netns/cni-72f3a665"}
	cmd := strings.Join(probeCommand(pod.NetNS, "https://1.1.1.1"), " ")
	node := &fakeNode{out: map[string]string{cmd: "0.000000\ngapdrill-probe-exit=7\n"}}
	reachable, err := PodReachable(context.Background(), node, "n1", pod, "https://1.1.1.1")
	if err != nil || reachable {
		t.Fatalf("got reachable=%v, %v; want an unreachable probe", reachable, err)
	}
	if len(node.ran) != 1 || !strings.Contains(node.ran[0], "nsenter --net=/var/run/netns/cni-72f3a665 -- curl") {
		t.Fatalf("ran %q, want curl inside the pod's network namespace", node.ran)
	}
}
