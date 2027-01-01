// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"encoding/json"
	"errors"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"github.com/gapdrill/gapdrill/internal/evidence"
)

func allowListInput() Input {
	hook := &evidence.Pod{Namespace: "web", Name: "web-migrate-x1", UID: "u1", Owner: "Job web-migrate (Helm post-install hook)"}
	agent := &evidence.Pod{Namespace: "web", Name: "agent-x2", UID: "u2", Owner: "DaemonSet agent"}
	loose := &evidence.Pod{Namespace: "web", Name: "loose", UID: "u3"}
	ip := netip.MustParseAddr("10.244.0.7")
	dns := func(sec int, pod *evidence.Pod, name, qtype, rcode string) evidence.Item {
		return evidence.Item{Kind: evidence.DNSQuery, Time: at(sec), Pod: pod, Client: ip, QName: name, QType: qtype, Reason: rcode}
	}
	return Input{
		Drill: "web", Started: t0, Finished: at(200), SearchDomains: []string{"corp.example"},
		Isolation: Isolation{Verified: true, ReachableBefore: true, AllowedHosts: []AllowedHost{
			{Host: "pypi.org", Port: 443, Addresses: []string{"151.101.0.223"}},
			{Host: "files.pythonhosted.org", Addresses: []string{"151.101.1.63"}},
			{Host: "10.20.0.0/16", Addresses: []string{"10.20.0.0/16"}},
			// Looked up by nothing, and stale data must not survive a build.
			{Host: "mirror.example", Port: 443, Addresses: []string{"192.0.2.1"}, LookedUpBy: []AllowedLookup{{Workload: "stale", Count: 9}}},
		}},
		Operations: []OperationRun{{Name: "install", Type: "helmInstall", Start: at(0), End: at(100), Err: errors.New("hook failed")}},
		Evidence: []evidence.Item{
			dns(10, hook, "pypi.org", "A", "NOERROR"),
			dns(11, hook, "pypi.org", "AAAA", "NOERROR"),
			dns(12, hook, "pypi.org.corp.example", "A", "NXDOMAIN"), // a search expansion of an allowed name
			dns(13, agent, "PyPI.org", "A", "NOERROR"),
			dns(14, hook, "files.pypi.org", "A", "NXDOMAIN"), // below an allowed name: blocked
			dns(15, hook, "telemetry.example.com", "A", "NXDOMAIN"),
			dns(16, loose, "files.pythonhosted.org", "A", "NOERROR"),
			dns(17, nil, "files.pythonhosted.org", "A", "NOERROR"),
			// An address entry allows no name: CoreDNS doesn't pin it.
			dns(18, hook, "10.20.0.0/16", "A", "NXDOMAIN"),
		},
	}
}

// Lookups of allowed names aren't findings: the site lets them through. They
// are recorded per workload, and the rest of the lookups stay findings.
func TestAllowListLookups(t *testing.T) {
	in := allowListInput()
	r := Build(in)
	var hosts []string
	for _, f := range r.Operations[0].Findings {
		hosts = append(hosts, f.Host)
	}
	if want := []string{"files.pypi.org", "telemetry.example.com", "10.20.0.0/16"}; !reflect.DeepEqual(hosts, want) {
		t.Errorf("blocked lookups %v, want %v", hosts, want)
	}
	want := []AllowedHost{
		{Host: "pypi.org", Port: 443, Addresses: []string{"151.101.0.223"}, LookedUpBy: []AllowedLookup{
			{Workload: "DaemonSet agent", Count: 1},
			{Workload: "Job web-migrate (Helm post-install hook)", Count: 2},
		}},
		{Host: "files.pythonhosted.org", Addresses: []string{"151.101.1.63"}, LookedUpBy: []AllowedLookup{
			{Workload: "a pod at 10.244.0.7", Count: 1},
			{Workload: "pod web/loose", Count: 1},
		}},
		{Host: "10.20.0.0/16", Addresses: []string{"10.20.0.0/16"}},
		{Host: "mirror.example", Port: 443, Addresses: []string{"192.0.2.1"}},
	}
	if !reflect.DeepEqual(r.Isolation.AllowedHosts, want) {
		t.Errorf("allow-list\n%+v\nwant\n%+v", r.Isolation.AllowedHosts, want)
	}
	if in.Isolation.AllowedHosts[3].LookedUpBy == nil {
		t.Error("Build changed its input's allow-list")
	}
	in.Isolation.AllowedHosts = nil
	if got := Build(in).Isolation.AllowedHosts; got != nil {
		t.Errorf("a drill without an allow-list reports %#v", got)
	}
}

func TestAllowListMarkdown(t *testing.T) {
	r := Build(allowListInput())
	md := r.Markdown()
	for _, want := range []string{
		"**Allow-list · ✗ Failed:** 1 of 1 operation failed. 4 allow-list entries were let through.",
		"## Allowed hosts\n\nThe drill let these through, the way a site's allow-list does. Every other outside name got NXDOMAIN, and every other address was rejected.\n\n| Allowed | Addresses | Looked up by |\n|---|---|---|\n",
		"| `pypi.org:443` | 151.101.0.223 | DaemonSet agent (1), Job web-migrate (Helm post-install hook) (2) |\n",
		"| `10.20.0.0/16` | 10.20.0.0/16 | – (addresses need no lookup) |\n",
		"| `mirror.example:443` | 192.0.2.1 | nothing, during the drill |\n",
		"Nothing looked up `mirror.example:443` during the drill. Operations this drill didn't run may need it; if nothing does, the allow-list can do without it.\n",
		"- Nodes and pods could reach only the cluster, the bundle registry and the allowed hosts (iptables and ip6tables rules inside each node).\n",
		"- Names outside the cluster got NXDOMAIN from CoreDNS, except the allowed names, which resolved to the addresses they had when the drill began.\n",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown is missing %q:\n%s", want, md)
		}
	}

	// Two unused names, one entry, and a learn run.
	in := allowListInput()
	in.Isolation.Learn = true
	in.Isolation.AllowedHosts = []AllowedHost{in.Isolation.AllowedHosts[3], {Host: "other.example", Addresses: []string{"192.0.2.2"}}}
	in.Evidence = nil
	in.Operations[0].Err = nil
	md = Build(in).Markdown()
	for _, want := range []string{
		"**Allow-list · Learn run · ✓ Passed:** the operation passed. Nodes could pull images from upstream registries. 2 allow-list entries were let through.",
		"Nothing looked up `mirror.example:443` and `other.example` during the drill. Operations this drill didn't run may need them; if nothing does, the allow-list can do without them.\n",
		"- Learn run: pods could reach only the cluster, the bundle registry and the allowed hosts (iptables",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown is missing %q:\n%s", want, md)
		}
	}
	in.Isolation.AllowedHosts = in.Isolation.AllowedHosts[:1]
	if label, detail := Build(in).Outcome(); !strings.Contains(label, "Allow-list") || !strings.HasSuffix(detail, " 1 allow-list entry was let through.") {
		t.Errorf("outcome %q %q", label, detail)
	}

	// Addresses alone allow no name.
	addrs := allowListInput()
	addrs.Isolation.AllowedHosts = []AllowedHost{{Host: "10.20.0.0/16", Addresses: []string{"10.20.0.0/16"}}}
	md = Build(addrs).Markdown()
	if !strings.Contains(md, "- Nodes and pods could reach only the cluster, the bundle registry and the allowed hosts (iptables") || !strings.Contains(md, "- Names outside the cluster got NXDOMAIN from CoreDNS.\n") {
		t.Errorf("an allow-list of addresses:\n%s", md)
	}

	// Without an allow-list nothing changes, and an online control run
	// never claims one.
	plain := allowListInput()
	plain.Isolation.AllowedHosts = nil
	md = Build(plain).Markdown()
	if strings.Contains(md, "Allow") || !strings.Contains(md, "- Nodes and pods could reach only the cluster and the bundle registry (iptables") || !strings.Contains(md, "- Names outside the cluster got NXDOMAIN from CoreDNS.\n") {
		t.Errorf("markdown without an allow-list changed:\n%s", md)
	}
	online := allowListInput()
	online.Isolation.Online = true
	if md := Build(online).Markdown(); strings.Contains(md, "Allow") {
		t.Errorf("an online control run mentions an allow-list:\n%s", md)
	}
}

func TestAllowedHostEntry(t *testing.T) {
	for _, tc := range []struct {
		h      AllowedHost
		entry  string
		isName bool
	}{
		{AllowedHost{Host: "pypi.org"}, "pypi.org", true},
		{AllowedHost{Host: "pypi.org", Port: 443}, "pypi.org:443", true},
		{AllowedHost{Host: "10.0.0.1", Port: 53}, "10.0.0.1:53", false},
		{AllowedHost{Host: "10.0.0.0/8"}, "10.0.0.0/8", false},
		{AllowedHost{Host: "2001:db8::1", Port: 443}, "[2001:db8::1]:443", false},
		{AllowedHost{Host: "2001:db8::/32"}, "2001:db8::/32", false},
	} {
		if got := tc.h.Entry(); got != tc.entry {
			t.Errorf("%+v.Entry() = %q, want %q", tc.h, got, tc.entry)
		}
		if got := tc.h.IsName(); got != tc.isName {
			t.Errorf("%+v.IsName() = %v, want %v", tc.h, got, tc.isName)
		}
	}
}

// A report from an allow-list drill passes a gate only if the gate lists
// every entry the drill let through.
func TestCheckAllowedHosts(t *testing.T) {
	r := &Report{Isolation: Isolation{AllowedHosts: []AllowedHost{{Host: "pypi.org", Port: 443}, {Host: "2001:db8::1", Port: 53}}}}
	if got := r.CheckAllowedHosts([]string{"pypi.org:443", "[2001:db8::1]:53", "extra.example"}); len(got) != 0 {
		t.Errorf("all listed: %v", got)
	}
	got := r.CheckAllowedHosts([]string{"pypi.org"})
	want := []string{
		"The drill let pypi.org:443 through, and --allow-host doesn't list it. A site that blocks it may fail where the drill passed.",
		"The drill let [2001:db8::1]:53 through, and --allow-host doesn't list it. A site that blocks it may fail where the drill passed.",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got := (&Report{}).CheckAllowedHosts(nil); len(got) != 0 {
		t.Errorf("a drill without an allow-list: %v", got)
	}
}

// The egress inventory lists the allowed hosts the release looked up, marked
// as allowed, next to the blocked ones.
func TestEgressBOMAllowedHosts(t *testing.T) {
	r := Build(allowListInput())
	b, err := r.EgressBOM("urn:uuid:00000000-0000-0000-0000-000000000000")
	if err != nil {
		t.Fatal(err)
	}
	var bom struct {
		Services []struct {
			Name       string `json:"name"`
			Properties []struct{ Name, Value string }
		} `json:"services"`
	}
	if err := json.Unmarshal(b, &bom); err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, s := range bom.Services {
		for _, p := range s.Properties {
			got[s.Name] = append(got[s.Name], p.Name+"="+p.Value)
		}
	}
	want := map[string][]string{
		"pypi.org":               {"gapdrill:allowed=true", "gapdrill:workload=DaemonSet agent", "gapdrill:lookups=1", "gapdrill:workload=Job web-migrate (Helm post-install hook)", "gapdrill:lookups=2"},
		"files.pythonhosted.org": {"gapdrill:allowed=true", "gapdrill:workload=a pod at 10.244.0.7", "gapdrill:lookups=1", "gapdrill:workload=pod web/loose", "gapdrill:lookups=1"},
		"files.pypi.org":         {"gapdrill:workload=Job web-migrate (Helm post-install hook)", "gapdrill:lookups=1"},
		"telemetry.example.com":  {"gapdrill:workload=Job web-migrate (Helm post-install hook)", "gapdrill:lookups=1"},
		"10.20.0.0/16":           {"gapdrill:workload=Job web-migrate (Helm post-install hook)", "gapdrill:lookups=1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("services\n%v\nwant\n%v", got, want)
	}
}
