// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/gapdrill/gapdrill/internal/check"
	"github.com/gapdrill/gapdrill/internal/cluster"
	"github.com/gapdrill/gapdrill/internal/dnsmon"
	"github.com/gapdrill/gapdrill/internal/evidence"
	"github.com/gapdrill/gapdrill/internal/learn"
	"github.com/gapdrill/gapdrill/internal/lifetime"
	"github.com/gapdrill/gapdrill/internal/lockdown"
	"github.com/gapdrill/gapdrill/internal/mirror"
	"github.com/gapdrill/gapdrill/internal/observe"
	"github.com/gapdrill/gapdrill/internal/ops"
	"github.com/gapdrill/gapdrill/internal/registry"
	"github.com/gapdrill/gapdrill/internal/report"
	"github.com/gapdrill/gapdrill/internal/spec"
)

// prepare starts the bundle registry and copies the bundle into it while the
// cluster is created, since the two don't depend on each other.
func (r *run) prepare(ctx context.Context) error {
	var wg sync.WaitGroup
	var bundleErr, clusterErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		bundleErr = r.prepareBundle(ctx)
	}()
	go func() {
		defer wg.Done()
		r.cluster, clusterErr = cluster.Create(cluster.Options{
			Name:           r.name,
			Network:        r.name,
			NodeImage:      r.drill.Cluster.NodeImage,
			KubeconfigPath: filepath.Join(r.tmpDir, "kubeconfig"),
		})
	}()
	wg.Wait()
	for _, w := range r.bundleWarnings {
		r.warnIsolation("%s", w)
	}
	if err := errors.Join(bundleErr, clusterErr); err != nil {
		return err
	}

	cfg, err := clientcmd.BuildConfigFromFlags("", r.cluster.KubeconfigPath)
	if err != nil {
		return err
	}
	cfg.QPS, cfg.Burst = 50, 100
	if r.cs, err = kubernetes.NewForConfig(cfg); err != nil {
		return err
	}
	r.dyn, err = dynamic.NewForConfig(cfg)
	return err
}

func (r *run) prepareBundle(ctx context.Context) error {
	reg, err := registry.Start(ctx, r.docker, r.name+"-registry", r.name, map[string]string{runLabel: r.id})
	if err != nil {
		return err
	}
	r.registry = reg
	arch := strings.TrimPrefix(r.env.Platform, "linux/")
	r.bundleDigests = make(map[string]string, len(r.images))
	for _, img := range r.images {
		r.p.detail("copying %s", img)
		var digest string
		if r.archive != nil {
			digest, err = r.archive.Push(ctx, reg, img)
		} else {
			digest, err = reg.Copy(ctx, img, arch)
		}
		if err != nil {
			return err
		}
		r.bundleDigests[img.String()] = digest
		if r.override != nil {
			if err := r.serveAsSite(ctx, img, digest); err != nil {
				return err
			}
		}
	}
	return nil
}

// serveAsSite serves a bundle image under the site registry's names for it.
// Two bundle images can move to the same name, such as docker.io/acme/web
// and quay.io/acme/web: the first keeps it.
func (r *run) serveAsSite(ctx context.Context, img mirror.Image, digest string) error {
	if r.siteImages == nil {
		r.siteImages, r.siteRepos = map[string]string{}, map[string]string{}
	}
	for _, site := range img.SiteImages(check.OverrideRegistry) {
		if first, ok := r.siteImages[site.String()]; ok {
			r.bundleWarnings = append(r.bundleWarnings, fmt.Sprintf("%s and %s both move to %s; the site registry serves %s", first, img, site, first))
			continue
		}
		if err := r.registry.Alias(ctx, img, digest, site); err != nil {
			return err
		}
		r.siteImages[site.String()] = img.String()
		r.siteRepos[site.Registry+"/"+site.Repository] = img.Registry + "/" + img.Repository
	}
	return nil
}

// bundleName gives the bundle's name for an image a registry override drill
// served under the site registry's name, keeping its tag or digest, and
// returns other references as they are.
func (r *run) bundleName(ref string) string {
	img, err := mirror.Parse(ref)
	if err != nil {
		return ref
	}
	repo, ok := r.siteRepos[img.Registry+"/"+img.Repository]
	if !ok {
		return ref
	}
	if img.Digest != "" {
		return repo + "@" + img.Digest
	}
	return repo + ":" + img.Tag
}

// isolate points containerd at the bundle registry, makes CoreDNS answer
// like a disconnected site and installs the egress rules.
func (r *run) isolate(ctx context.Context) error {
	nodes := r.cluster.Nodes()

	files := mirror.HostsFiles(r.registry.NodeAddr, r.registries())
	if r.o.Learn || r.o.online {
		files = mirror.LearnHostsFiles(r.registry.NodeAddr, r.registries())
	}
	if r.override != nil {
		site := mirror.SiteHostsFiles(r.registry.NodeAddr, check.OverrideRegistry)
		if r.o.online {
			// Online, other registries' names fall back to the registries
			// themselves, so the control run tells a value that didn't move
			// an image from any other failure.
			delete(site, "_default/hosts.toml")
			maps.Copy(files, site)
		} else {
			files = site
		}
	}
	for _, node := range nodes {
		for rel, content := range files {
			if err := r.cluster.WriteFile(ctx, node, path.Join(mirror.HostsDir, rel), content); err != nil {
				return err
			}
		}
	}
	switch {
	case r.override != nil && !r.o.online:
		r.p.detail("containerd on %d node%s pulls only images named %s/…, from the bundle registry at %s; no other registry's names are served", len(nodes), plural(len(nodes)), check.OverrideRegistry, r.registry.NodeAddr)
	case r.o.Learn || r.o.online:
		r.p.detail("containerd on %d node%s asks the bundle registry at %s first, then the image's own registry", len(nodes), plural(len(nodes)), r.registry.NodeAddr)
	default:
		r.p.detail("containerd on %d node%s pulls only from the bundle registry at %s", len(nodes), plural(len(nodes)), r.registry.NodeAddr)
	}
	if r.o.online {
		// The control run differs from the drill in one thing: the network.
		// Without it, every failure would look like one that fails online.
		r.iso.Online, r.iso.ProbeURL = true, r.o.ProbeURL
		reachable, err := lockdown.Reachable(ctx, r.cluster, nodes[0], r.o.ProbeURL)
		if err != nil {
			return fmt.Errorf("the control run couldn't probe %s: %w", r.o.ProbeURL, err)
		}
		if !reachable {
			return fmt.Errorf("the control run can't reach %s, so it can't tell offline failures from others", r.o.ProbeURL)
		}
		r.iso.ReachableBefore = true
		// The drill's operations start once CoreDNS is ready, and so do the
		// control's, so an early lookup can't fail in one run only.
		if err := r.waitForCoreDNS(ctx); err != nil {
			return fmt.Errorf("CoreDNS didn't become ready for the control run: %w", err)
		}
		r.isolatedAt = time.Now()
		r.p.detail("control run: %s is reachable; no egress rules, and names outside the cluster resolve", r.o.ProbeURL)
		return nil
	}

	if out, err := r.cluster.Exec(ctx, nodes[0], "cat", "/etc/resolv.conf"); err == nil {
		r.searchDomains = searchDomains(out)
	}

	subnets, err := r.docker.NetworkSubnets(ctx, r.name)
	if err != nil {
		return err
	}
	network := lockdown.Network{
		PodCIDR:     netip.MustParsePrefix(cluster.PodCIDR),
		ServiceCIDR: netip.MustParsePrefix(cluster.ServiceCIDR),
		NodesOnline: r.o.Learn,
		Allowed:     r.allowed,
	}
	for _, s := range subnets {
		network.NodeSubnets = append(network.NodeSubnets, s.Prefix)
		if s.Gateway.IsValid() {
			network.Gateways = append(network.Gateways, s.Gateway)
		}
	}

	r.iso.ProbeURL = r.o.ProbeURL
	reachable, err := lockdown.Reachable(ctx, r.cluster, nodes[0], r.o.ProbeURL)
	if err != nil {
		r.warnIsolation("couldn't probe %s from node %s before isolation: %v", r.o.ProbeURL, nodes[0], err)
	}
	r.iso.ReachableBefore = reachable
	// The same probe from a pod's network proves the pod check below can
	// succeed, so its failing after isolation means something.
	before := r.probeFromPods(ctx)
	for _, problem := range before.problems {
		r.warnIsolation("couldn't probe %s from a pod before isolation: %s", r.o.ProbeURL, problem)
	}
	r.iso.PodReachableBefore = before.complete() && len(before.reached) == len(before.pods)
	for _, node := range nodes {
		warnings, err := lockdown.Apply(ctx, r.cluster, node, network)
		r.iso.Warnings = append(r.iso.Warnings, warnings...)
		if err != nil {
			return fmt.Errorf("isolation failed: %w", err)
		}
	}
	if n := len(r.iso.AllowedHosts); n > 0 {
		r.p.detail("egress rules installed on %d node%s; they let %d allow-list entr%s through", len(nodes), plural(len(nodes)), n, entries(n))
	} else {
		r.p.detail("egress rules installed on %d node%s", len(nodes), plural(len(nodes)))
	}

	if err := r.offlineDNS(ctx); err != nil {
		return err
	}
	r.isolatedAt = time.Now()
	if n := len(r.pins); n > 0 {
		r.p.detail("CoreDNS answers NXDOMAIN for names outside the cluster, except %d allowed name%s, pinned to the addresses %s had as the drill began", n, plural(n), pronounFor(n))
	} else {
		r.p.detail("CoreDNS answers NXDOMAIN for names outside the cluster")
	}
	return nil
}

// offlineDNS replaces the CoreDNS configuration and restarts CoreDNS, so the
// new configuration is live before any operation runs.
func (r *run) offlineDNS(ctx context.Context) error {
	cms := r.cs.CoreV1().ConfigMaps("kube-system")
	cm, err := cms.Get(ctx, "coredns", metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read the CoreDNS configuration: %w", err)
	}
	if cm.Data == nil {
		cm.Data = map[string]string{}
	}
	cm.Data["Corefile"] = dnsmon.Corefile(r.pins...)
	if _, err := cms.Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update the CoreDNS configuration: %w", err)
	}
	pods := r.cs.CoreV1().Pods("kube-system")
	if err := pods.DeleteCollection(ctx, metav1.DeleteOptions{}, coreDNSPods); err != nil {
		return fmt.Errorf("restart CoreDNS: %w", err)
	}
	if err := r.waitForCoreDNS(ctx); err != nil {
		return fmt.Errorf("CoreDNS didn't become ready with the offline configuration: %w", err)
	}
	return nil
}

var coreDNSPods = metav1.ListOptions{LabelSelector: "k8s-app=kube-dns"}

// waitForCoreDNS waits until every CoreDNS replica is ready and no old pod
// is still shutting down.
func (r *run) waitForCoreDNS(ctx context.Context) error {
	pods := r.cs.CoreV1().Pods("kube-system")
	return wait.PollUntilContextTimeout(ctx, time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		d, err := r.cs.AppsV1().Deployments("kube-system").Get(ctx, "coredns", metav1.GetOptions{})
		if err != nil || d.Spec.Replicas == nil {
			return false, nil
		}
		list, err := pods.List(ctx, coreDNSPods)
		if err != nil {
			return false, nil
		}
		ready := 0
		for i := range list.Items {
			p := &list.Items[i]
			if p.DeletionTimestamp != nil {
				return false, nil // an old pod is still shutting down
			}
			if podReady(p) {
				ready++
			}
		}
		want := int(*d.Spec.Replicas)
		return ready == want && len(list.Items) == want, nil
	})
}

// verify proves the nodes can no longer reach the probe URL.
func (r *run) verify(ctx context.Context) error {
	if r.o.online {
		return nil // nothing was cut off
	}
	if r.o.Learn {
		// The nodes are online on purpose, so containerd can pull what the
		// bundle lacks. Only the pod check below applies.
		r.iso.Learn = true
		r.p.detail("learn run: the nodes stay online for image pulls; the pods are cut off")
	} else {
		for _, node := range r.cluster.Nodes() {
			reachable, err := lockdown.Reachable(ctx, r.cluster, node, r.o.ProbeURL)
			if err != nil {
				return fmt.Errorf("can't verify isolation from node %s: %w", node, err)
			}
			if reachable {
				return fmt.Errorf("isolation failed: %s is still reachable from node %s", r.o.ProbeURL, node)
			}
		}
		r.iso.Verified = true
		if r.iso.ReachableBefore {
			r.p.detail("%s was reachable from the node before isolation and isn't now", r.o.ProbeURL)
		} else {
			r.p.warnf("%s wasn't reachable before isolation either, so the check proves less than usual (is the host offline?)", r.o.ProbeURL)
		}
	}

	// Workloads reach the outside through the pod network, not the node's,
	// so probe from a pod's network namespace too.
	after := r.probeFromPods(ctx)
	if len(after.reached) > 0 {
		return fmt.Errorf("isolation failed: %s is still reachable from the pod network (pod %s)", r.o.ProbeURL, strings.Join(after.reached, ", "))
	}
	for _, problem := range after.problems {
		r.warnIsolation("pod egress wasn't verified: %s", problem)
	}
	r.iso.ProbePods = after.pods
	r.iso.PodVerified = after.complete()
	switch {
	case !r.iso.PodVerified:
	case r.iso.PodReachableBefore:
		r.p.detail("%s was reachable from pod %s before isolation and isn't now", r.o.ProbeURL, strings.Join(after.pods, ", "))
	default:
		r.p.warnf("%s wasn't reachable from a pod before isolation either, so the pod check proves less than usual", r.o.ProbeURL)
	}
	return nil
}

// podNetworkWait bounds the wait for a ready pod on the pod network: kind
// reports a node ready before CoreDNS runs.
const podNetworkWait = 90 * time.Second

// podProbes is the outcome of probing from one pod's network on each node.
type podProbes struct {
	pods     []string // the pods probed, as namespace/name
	reached  []string // the pods that connected to the probe URL
	problems []string // the nodes that couldn't be probed, and why
}

// complete reports whether every node was probed.
func (p podProbes) complete() bool { return len(p.problems) == 0 && len(p.pods) > 0 }

// probeFromPods probes the probe URL from a pod's network namespace on every
// node. The cluster's own pods are used, so this works before the release is
// installed.
func (r *run) probeFromPods(ctx context.Context) podProbes {
	var res podProbes
	for _, node := range r.cluster.Nodes() {
		pod, err := r.waitForPodNetwork(ctx, node)
		if err != nil {
			res.problems = append(res.problems, fmt.Sprintf("node %s: %v", node, err))
			continue
		}
		reachable, err := lockdown.PodReachable(ctx, r.cluster, node, pod, r.o.ProbeURL)
		if err != nil {
			res.problems = append(res.problems, fmt.Sprintf("pod %s on node %s: %v", pod.Pod, node, err))
			continue
		}
		res.pods = append(res.pods, pod.Pod)
		if reachable {
			res.reached = append(res.reached, pod.Pod)
		}
	}
	return res
}

func (r *run) waitForPodNetwork(ctx context.Context, node string) (lockdown.PodNetwork, error) {
	var pod lockdown.PodNetwork
	var last error
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, podNetworkWait, true, func(ctx context.Context) (bool, error) {
		pod, last = lockdown.FindPodNetwork(ctx, r.cluster, node)
		return last == nil, nil
	})
	if err != nil && last != nil {
		return pod, last
	}
	return pod, err
}

// warnIsolation prints a warning and records it in the report's isolation
// section, where reviewers of the report will see it.
func (r *run) warnIsolation(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	r.p.warnf("%s", msg)
	r.iso.Warnings = append(r.iso.Warnings, msg)
}

func (r *run) operations(ctx context.Context) error {
	r.obs = observe.New(r.cs, r.p.debugf)
	if err := r.obs.Start(ctx); err != nil {
		return fmt.Errorf("watch the cluster: %w", err)
	}
	// A control run keeps the cluster's own CoreDNS configuration, which
	// doesn't log queries, and compares operations, not lookups.
	if !r.o.online {
		if err := r.obs.FollowDNS(ctx, r.isolatedAt); err != nil {
			return fmt.Errorf("follow CoreDNS logs: %w", err)
		}
	}

	if r.o.Learn {
		images, err := r.nodeImages(ctx)
		if err != nil {
			r.p.warnf("can't list the nodes' images, so this learn run won't list what the release pulled: %v", err)
		}
		r.imagesBefore = images
	}

	env := ops.Env{
		Kubeconfig:     r.cluster.KubeconfigPath,
		HelmBin:        r.helmBin,
		ChartRef:       r.drill.ChartRef(),
		Release:        r.drill.Release.Name,
		Namespace:      r.drill.Release.Namespace,
		ValuesFiles:    r.drill.ValuesFiles(),
		Set:            r.drill.Release.Set,
		Override:       r.override,
		Dir:            r.drill.Dir,
		Clientset:      r.cs,
		SkipNamespaces: observe.SystemNamespaces,
	}
	for _, declared := range r.drill.Operations {
		// Some operations depend on what earlier ones created, such as the
		// CronJobs an install made, so they're expanded only now.
		expanded, skip, err := ops.Expand(ctx, env, declared)
		switch {
		case err != nil:
			now := time.Now()
			r.record(declared, now, now, ops.Result{Err: err})
			continue
		case skip != "":
			now := time.Now()
			r.runs = append(r.runs, report.OperationRun{
				Name: declared.Name, Type: declared.Type(), Start: now, End: now, Skipped: skip,
			})
			r.p.skipped(declared.Name, skip)
			continue
		}
		for _, op := range expanded {
			start := time.Now()
			res := ops.Run(ctx, env, op)
			r.record(op, start, time.Now(), res)
			// Let late effects of this operation land in its window before the
			// next one starts.
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(op.SettlePeriod()):
			}
		}
	}
	return nil
}

func (r *run) record(op spec.Operation, start, end time.Time, res ops.Result) {
	r.runs = append(r.runs, report.OperationRun{
		Name: op.Name, Type: op.Type(), Start: start, End: end,
		Settle: op.SettlePeriod(), Err: res.Err, Output: res.Output,
	})
	r.p.operation(op.Name, res.Err, end.Sub(start))
}

// collect gathers the evidence that is only available at the end, then stops
// the observer. It is best effort: the drill may have failed part-way.
func (r *run) collect() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if r.obs != nil && r.registry != nil {
		if logs, err := r.registry.Logs(ctx, r.docker); err == nil {
			since := r.isolatedAt.Add(-time.Second).Truncate(time.Second)
			var misses []registry.Request
			for _, req := range registry.ParseAccessLog(logs) {
				if !req.FromContainerd() || req.Time.Before(since) {
					continue
				}
				switch {
				case req.Status == 404:
					misses = append(misses, req)
				case req.Status >= 200 && req.Status < 300:
					r.pulled = append(r.pulled, r.bundleName(req.UpstreamReference(r.servedRegistries())))
				}
			}
			for _, req := range registry.WithoutDigestFollowUps(misses) {
				r.obs.Add(evidence.Item{Kind: evidence.ManifestNotFound, Time: req.Time, Image: req.UpstreamReference(r.servedRegistries())})
			}
		} else {
			r.p.debugf("registry logs: %v", err)
		}
	}
	if r.obs != nil {
		r.obs.Stop()
	}
	if r.cluster != nil && !r.isolatedAt.IsZero() {
		for _, node := range r.cluster.Nodes() {
			r.iso.RejectedPackets += lockdown.Rejected(ctx, r.cluster, node)
		}
	}
	if r.cs != nil && r.dyn != nil && !r.isolatedAt.IsZero() {
		skip := make(map[string]bool, len(observe.SystemNamespaces))
		for _, ns := range observe.SystemNamespaces {
			skip[ns] = true
		}
		r.lifetime = lifetime.Collect(ctx, r.cs, r.dyn, skip, r.isolatedAt, time.Now())
	}
	if r.o.Learn && r.imagesBefore != nil {
		if after, err := r.nodeImages(ctx); err == nil {
			r.learned = learn.New(r.imagesBefore, after)
		} else {
			r.p.warnf("can't list the nodes' images, so this learn run won't list what the release pulled: %v", err)
		}
	}
}

// nodeImages lists the images on every node, as canonical references.
func (r *run) nodeImages(ctx context.Context) ([]string, error) {
	var refs []string
	for _, node := range r.cluster.Nodes() {
		out, err := r.cluster.Exec(ctx, node, learn.ImagesCommand...)
		if err != nil {
			return nil, fmt.Errorf("node %s: %w", node, err)
		}
		images, err := learn.ParseImages(out)
		if err != nil {
			return nil, fmt.Errorf("node %s: %w", node, err)
		}
		refs = append(refs, images...)
	}
	return refs, nil
}

// attributedEvidence ties each DNS query to the pod that held the client IP
// at the time, and drops evidence from the cluster's own components.
func (r *run) attributedEvidence() []evidence.Item {
	system := map[string]bool{}
	for _, ns := range observe.SystemNamespaces {
		system[ns] = true
	}
	var out []evidence.Item
	for _, e := range r.obs.Evidence() {
		if e.Kind == evidence.DNSQuery {
			if p, ok := r.obs.PodForIP(e.Client, e.Time); ok {
				if system[p.Namespace] {
					continue
				}
				e.Pod = &p
			}
		}
		out = append(out, e)
	}
	return out
}

// servedRegistries lists the registries whose names the bundle registry
// serves images under: the bundle's, and a registry override drill's site
// registry.
func (r *run) servedRegistries() []string {
	if r.override != nil {
		return append(r.registries(), check.OverrideRegistry)
	}
	return r.registries()
}

func (r *run) registries() []string {
	seen := map[string]bool{}
	var out []string
	for _, img := range r.images {
		if !seen[img.Registry] {
			seen[img.Registry] = true
			out = append(out, img.Registry)
		}
	}
	return out
}

func searchDomains(resolvConf string) []string {
	for _, line := range strings.Split(resolvConf, "\n") {
		if f := strings.Fields(line); len(f) > 1 && f[0] == "search" {
			return f[1:]
		}
	}
	return nil
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// entries returns the ending of "entr…" for n.
func entries(n int) string {
	if n == 1 {
		return "y"
	}
	return "ies"
}

// pronounFor returns "it" or "they" for n things.
func pronounFor(n int) string {
	if n == 1 {
		return "it"
	}
	return "they"
}
