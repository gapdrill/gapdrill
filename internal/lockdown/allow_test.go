// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package lockdown

import (
	"net/netip"
	"strings"
	"testing"
)

// name253 is a valid name of the longest length DNS allows.
var name253 = strings.Repeat("a.", 123) + "example"

func TestParseAllowance(t *testing.T) {
	for _, tc := range []struct {
		in, name, prefix string
		port             uint16
		str              string
	}{
		{in: "pypi.org", name: "pypi.org", str: "pypi.org"},
		{in: " PyPI.org. ", name: "pypi.org", str: "pypi.org"},
		{in: "pypi.org:443", name: "pypi.org", port: 443, str: "pypi.org:443"},
		{in: "my_svc.corp.example:8080", name: "my_svc.corp.example", port: 8080, str: "my_svc.corp.example:8080"},
		{in: "10.1.2.3", prefix: "10.1.2.3/32", str: "10.1.2.3"},
		{in: "10.1.2.3:53", prefix: "10.1.2.3/32", port: 53, str: "10.1.2.3:53"},
		{in: "10.1.2.3/8", prefix: "10.0.0.0/8", str: "10.0.0.0/8"},
		{in: "10.0.0.0/8:443", prefix: "10.0.0.0/8", port: 443, str: "10.0.0.0/8:443"},
		{in: "::ffff:10.1.2.3", prefix: "10.1.2.3/32", str: "10.1.2.3"},
		{in: "2001:db8::1", prefix: "2001:db8::1/128", str: "2001:db8::1"},
		{in: "[2001:db8::1]:443", prefix: "2001:db8::1/128", port: 443, str: "[2001:db8::1]:443"},
		{in: "2001:db8::/32", prefix: "2001:db8::/32", str: "2001:db8::/32"},
		{in: "pypi.org:65535", name: "pypi.org", port: 65535, str: "pypi.org:65535"},
		{in: name253, name: name253, str: name253},
	} {
		a, err := ParseAllowance(tc.in)
		if err != nil {
			t.Errorf("ParseAllowance(%q): %v", tc.in, err)
			continue
		}
		var prefix netip.Prefix
		if tc.prefix != "" {
			prefix = netip.MustParsePrefix(tc.prefix)
		}
		if a.Name != tc.name || a.Prefix != prefix || a.Port != tc.port {
			t.Errorf("ParseAllowance(%q) = %+v, want name %q prefix %q port %d", tc.in, a, tc.name, tc.prefix, tc.port)
		}
		if got := a.String(); got != tc.str {
			t.Errorf("ParseAllowance(%q).String() = %q, want %q", tc.in, got, tc.str)
		}
		if again, err := ParseAllowance(a.String()); err != nil || again != a {
			t.Errorf("ParseAllowance(%q) doesn't read back its own String(): %+v, %v", a.String(), again, err)
		}
	}
}

func TestParseAllowanceRejects(t *testing.T) {
	for in, want := range map[string]string{
		"":                                   "empty",
		"   ":                                "empty",
		"pypi.org:0":                         "port",
		"pypi.org:65536":                     "port",
		"pypi.org:https":                     "port",
		"*.pypi.org":                         "wildcards",
		"localhost":                          "needs a domain",
		"web.demo.svc.cluster.local":         "cluster domain",
		"cluster.local":                      "cluster domain",
		"-bad.example":                       "isn't a valid host name",
		"bad-.example":                       "isn't a valid host name",
		"a..example":                         "isn't a valid host name",
		"bad host.example":                   "isn't a valid host name",
		"bad\"host.example":                  "isn't a valid host name",
		"fe80::1%eth0":                       "zone",
		"::ffff:10.0.0.0/104":                "IPv4 range",
		strings.Repeat("a", 64) + ".example": "isn't a valid host name",
		"a" + name253:                        "longer than 253",
	} {
		_, err := ParseAllowance(in)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ParseAllowance(%q) = %v, want an error containing %q", in, err, want)
		}
	}
}

func TestDestinationCovers(t *testing.T) {
	anyPort := Destination{Prefix: netip.MustParsePrefix("1.1.1.0/24")}
	https := Destination{Prefix: netip.MustParsePrefix("1.1.1.1/32"), Port: 443}
	for _, tc := range []struct {
		d    Destination
		addr string
		port uint16
		want bool
	}{
		{anyPort, "1.1.1.1", 443, true},
		{anyPort, "1.1.1.1", 80, true},
		{anyPort, "::ffff:1.1.1.1", 80, true},
		{anyPort, "1.1.2.1", 443, false},
		{https, "1.1.1.1", 443, true},
		{https, "1.1.1.1", 80, false},
		{https, "1.1.1.2", 443, false},
	} {
		if got := tc.d.Covers(netip.MustParseAddr(tc.addr), tc.port); got != tc.want {
			t.Errorf("%+v.Covers(%s, %d) = %v, want %v", tc.d, tc.addr, tc.port, got, tc.want)
		}
	}
}

// Allowed destinations come after the gateway's REJECT, so no range can let
// the host through, and before the final REJECTs. A port allows TCP and UDP.
func TestRulesAllowDestinations(t *testing.T) {
	n := testNet
	n.Allowed = []Destination{
		{Prefix: netip.MustParsePrefix("151.101.0.223/32"), Port: 443},
		{Prefix: netip.MustParsePrefix("172.16.0.0/12")},
		{Prefix: netip.MustParsePrefix("2a04:4e42::223/128"), Port: 443},
	}
	got := join(Rules(IPv4, n))
	want := `iptables -w 5 -N GAPDRILL-EGRESS
iptables -w 5 -A GAPDRILL-EGRESS -o lo -j RETURN
iptables -w 5 -A GAPDRILL-EGRESS -m conntrack --ctstate ESTABLISHED,RELATED -j RETURN
iptables -w 5 -A GAPDRILL-EGRESS -d 172.18.0.1/32 -j REJECT --reject-with icmp-port-unreachable
iptables -w 5 -A GAPDRILL-EGRESS -d 127.0.0.0/8 -j RETURN
iptables -w 5 -A GAPDRILL-EGRESS -d 172.18.0.0/16 -j RETURN
iptables -w 5 -A GAPDRILL-EGRESS -d 10.244.0.0/16 -j RETURN
iptables -w 5 -A GAPDRILL-EGRESS -d 10.96.0.0/16 -j RETURN
iptables -w 5 -A GAPDRILL-EGRESS -d 151.101.0.223/32 -p tcp --dport 443 -j RETURN
iptables -w 5 -A GAPDRILL-EGRESS -d 151.101.0.223/32 -p udp --dport 443 -j RETURN
iptables -w 5 -A GAPDRILL-EGRESS -d 172.16.0.0/12 -j RETURN
iptables -w 5 -A GAPDRILL-EGRESS -p tcp -j REJECT --reject-with tcp-reset
iptables -w 5 -A GAPDRILL-EGRESS -j REJECT --reject-with icmp-port-unreachable
iptables -w 5 -I OUTPUT 1 -j GAPDRILL-EGRESS
iptables -w 5 -I FORWARD 1 -j GAPDRILL-EGRESS`
	if got != want {
		t.Errorf("IPv4 rules:\n%s\n\nwant:\n%s", got, want)
	}
	got6 := join(Rules(IPv6, n))
	if !strings.Contains(got6, "ip6tables -w 5 -A GAPDRILL-EGRESS -d 2a04:4e42::223/128 -p tcp --dport 443 -j RETURN\nip6tables -w 5 -A GAPDRILL-EGRESS -d 2a04:4e42::223/128 -p udp --dport 443 -j RETURN\nip6tables -w 5 -A GAPDRILL-EGRESS -p tcp -j REJECT") {
		t.Errorf("IPv6 rules don't allow the IPv6 destination before the REJECTs:\n%s", got6)
	}
	if strings.Contains(got6, "151.101") || strings.Contains(got6, "172.16") {
		t.Errorf("IPv4 destinations leaked into ip6tables rules:\n%s", got6)
	}
}
