# 0006. Probe egress from the pod network

## Problem

A strict drill proved isolation from the node: `curl` on the node reached the
probe URL before the egress rules were installed, and failed after. Workloads
don't send traffic from the node, though. A pod's connection leaves its
network namespace, crosses the node's `FORWARD` chain and is masqueraded on
the way out. That path was checked only by the presence of the rules. A learn
run, whose nodes stay online on purpose, verified nothing at all.

The node probe also treated any failed command as "unreachable". If `curl`
were missing, or the command failed for another reason, the drill would have
reported isolation as verified.

## Design

### A probe that proves what it says

Every probe runs `curl` with `--write-out '%{time_connect}'` inside a shell
that prints curl's exit code. A probe is:

- **reachable** when curl exits 0, or when `time_connect` is positive. A TLS
  error or a timeout after the TCP connection was made still means the path
  out is open.
- **unreachable** only when curl exits 7 (couldn't connect) or 28 (timed out)
  without connecting.
- **an error** in every other case: `nsenter` failing, curl missing, a name
  that didn't resolve. An error is never read as unreachable.

After isolation, a node probe error stops a strict drill with exit 2, like a
reachable probe URL.

### Entering a pod's network

On each node, gapdrill lists the ready pod sandboxes with
`crictl pods --state ready --output json`, cluster pods first. It inspects
them with `crictl inspectp` until it finds one on the pod network
(`status.linux.namespaces.options.network` is `POD`). That sandbox's network
namespace path comes from the runtime spec, for example
`/var/run/netns/cni-…`. The probe then runs on the node as
`nsenter --net=<path> -- curl …`.

The packets leave through the pod's veth and cross the same `FORWARD` chain
and masquerade rules as a workload's, so the probe tests the real path
without an extra image or pod. The probe uses the cluster's own pods
(CoreDNS on kind), so it works before the release is installed and with any
bundle.

The probe runs twice. Before the rules are installed, it must connect: that
proves a pod probe can succeed. kind reports a node ready before CoreDNS runs,
so gapdrill waits up to 90 seconds for a ready pod. After isolation, the
offline CoreDNS configuration restarts the CoreDNS pods, so the second probe
finds a pod again.

### Results

| Outcome after isolation | Strict run | Learn run |
|---|---|---|
| A pod connects | Exit 2: isolation failed | Exit 2: isolation failed |
| Every node's pod fails to connect | `podVerified: true` | `podVerified: true` |
| No pod found, or the probe errors | Warning; `podVerified: false` | Warning; `podVerified: false` |

The report adds `isolation.podVerified`, `isolation.podReachableBefore` and
`isolation.probePods`. These are additions to `gapdrill/report/v1alpha1`. A
pod that couldn't be probed is a warning, not a failed drill: the node check
and the rule checks still hold. A release gate needs the proof, though, so
`gapdrill verify-report` requires both pod fields. Reports from earlier
versions don't have them and don't pass the gate.

## Alternatives considered

- **A probe pod.** It would need an image with an HTTP client in the bundle
  registry. gapdrill would have to ship one, or rely on one from the bundle.
  Entering an existing pod's namespace needs neither.
- **Attributing rejected packets instead.** Counting `REJECT` hits per pod
  shows what workloads tried, not that the path is closed. It's planned
  separately (blocked-connection attribution in the roadmap).

## Limits

- Pods with `hostNetwork: true` share the node's network. In a strict run,
  the node probe covers them; in a learn run they are online, as before.
- The probe tests one pod per node. All pods on a node share the same
  `FORWARD` chain, so one is representative of the rules. It isn't
  representative of a pod that sets its own routes or uses another CNI
  network.
