// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gapdrill/gapdrill/internal/dnsmon"
	"github.com/gapdrill/gapdrill/internal/lockdown"
	"github.com/gapdrill/gapdrill/internal/report"
	"github.com/gapdrill/gapdrill/internal/spec"
)

// fakeDNS replaces lookupNetIP for a test and counts lookups by name.
func fakeDNS(t *testing.T, answers map[string][]string) map[string]int {
	t.Helper()
	calls := map[string]int{}
	old := lookupNetIP
	t.Cleanup(func() { lookupNetIP = old })
	lookupNetIP = func(_ context.Context, network, host string) ([]netip.Addr, error) {
		if network != "ip" {
			t.Errorf("lookup of %s on network %q, want ip", host, network)
		}
		calls[host]++
		found, ok := answers[host]
		if !ok {
			return nil, errors.New("no such host")
		}
		var out []netip.Addr
		for _, a := range found {
			out = append(out, netip.MustParseAddr(a))
		}
		return out, nil
	}
	return calls
}

func TestLoadAllowList(t *testing.T) {
	calls := fakeDNS(t, map[string][]string{
		// Unsorted, mapped, zoned and duplicated, as resolvers can answer.
		"pypi.org": {"151.101.64.223", "2a04:4e42::223%eth0", "::ffff:151.101.0.223", "151.101.64.223"},
	})
	r := &run{o: Options{ProbeURL: DefaultProbeURL, AllowHosts: []string{"pypi.org:443", "10.20.0.0/16", "pypi.org:80", "[2001:db8::1]:53"}}}
	if err := r.loadAllowList(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls["pypi.org"] != 1 {
		t.Errorf("pypi.org was looked up %d times, want once: every entry for a name must share its addresses", calls["pypi.org"])
	}
	v4a, v4b, v6 := netip.MustParseAddr("151.101.0.223"), netip.MustParseAddr("151.101.64.223"), netip.MustParseAddr("2a04:4e42::223")
	if want := []dnsmon.Pin{{Name: "pypi.org", Addrs: []netip.Addr{v4a, v4b, v6}}}; !reflect.DeepEqual(r.pins, want) {
		t.Errorf("pins %v, want %v", r.pins, want)
	}
	single := func(a netip.Addr) netip.Prefix { return netip.PrefixFrom(a, a.BitLen()) }
	wantAllowed := []lockdown.Destination{
		{Prefix: single(v4a), Port: 443}, {Prefix: single(v4b), Port: 443}, {Prefix: single(v6), Port: 443},
		{Prefix: netip.MustParsePrefix("10.20.0.0/16")},
		{Prefix: single(v4a), Port: 80}, {Prefix: single(v4b), Port: 80}, {Prefix: single(v6), Port: 80},
		{Prefix: netip.MustParsePrefix("2001:db8::1/128"), Port: 53},
	}
	if !reflect.DeepEqual(r.allowed, wantAllowed) {
		t.Errorf("allowed %v, want %v", r.allowed, wantAllowed)
	}
	addrs := []string{"151.101.0.223", "151.101.64.223", "2a04:4e42::223"}
	wantHosts := []report.AllowedHost{
		{Host: "pypi.org", Port: 443, Addresses: addrs},
		{Host: "10.20.0.0/16", Addresses: []string{"10.20.0.0/16"}},
		{Host: "pypi.org", Port: 80, Addresses: addrs},
		{Host: "2001:db8::1", Port: 53, Addresses: []string{"2001:db8::1"}},
	}
	if !reflect.DeepEqual(r.iso.AllowedHosts, wantHosts) {
		t.Errorf("report allow-list %+v, want %+v", r.iso.AllowedHosts, wantHosts)
	}
}

func TestLoadAllowListErrors(t *testing.T) {
	fakeDNS(t, map[string][]string{
		"pypi.org":      {"151.101.0.223"},
		"empty.example": {},
		"probe.example": {"203.0.113.9"},
	})
	for _, tc := range []struct {
		name, probe string
		allow       []string
		want        string
	}{
		{"unresolvable", "", []string{"nowhere.example"}, "nowhere.example doesn't resolve from this machine"},
		{"no addresses", "", []string{"empty.example"}, "empty.example resolves to no addresses"},
		{"invalid entry", "", []string{"*.pypi.org"}, "wildcards"},
		{"probe address in a range", "", []string{"1.1.1.0/24"}, "1.1.1.1, port 443, is allowed"},
		{"probe address and port", "", []string{"1.1.1.1:443"}, "lets the probe https://1.1.1.1 through"},
		{"probe name allowed", "https://pypi.org/simple", []string{"pypi.org:443"}, "pypi.org is allowed"},
		{"probe name's address allowed", "http://probe.example", []string{"203.0.113.0/24:80"}, "203.0.113.9, port 80, is allowed"},
		{"probe port given", "https://probe.example:8443", []string{"203.0.113.9:8443"}, "port 8443, is allowed"},
		{"invalid probe", "://nope", []string{"pypi.org"}, "invalid --probe-url"},
		{"probe without a host", "https://", []string{"pypi.org"}, "invalid --probe-url"},
		{"probe name in another case", "https://PyPI.org./simple", []string{"pypi.org:443"}, "pypi.org is allowed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := tc.probe
			if probe == "" {
				probe = DefaultProbeURL
			}
			r := &run{o: Options{ProbeURL: probe, AllowHosts: tc.allow}}
			err := r.loadAllowList(t.Context())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

// The probe stays cut off when the allow-list covers its address on another
// port, or a name that resolves elsewhere, or when its name doesn't resolve.
func TestLoadAllowListKeepsProbeCutOff(t *testing.T) {
	fakeDNS(t, map[string][]string{"pypi.org": {"151.101.0.223"}, "probe.example": {"203.0.113.9"}})
	for _, tc := range []struct{ probe, allow string }{
		{DefaultProbeURL, "1.1.1.1:53"},
		{"http://probe.example", "203.0.113.9:443"},
		{"https://probe.example", "pypi.org"},
		{"https://unresolvable.example", "pypi.org"},
	} {
		r := &run{o: Options{ProbeURL: tc.probe, AllowHosts: []string{tc.allow}}}
		if err := r.loadAllowList(t.Context()); err != nil {
			t.Errorf("probe %s, allow %s: %v", tc.probe, tc.allow, err)
		}
	}
}

// The online control run cuts nothing off, so it resolves no allow-list.
func TestLoadSkipsAllowListOnline(t *testing.T) {
	calls := fakeDNS(t, map[string][]string{"pypi.org": {"151.101.0.223"}})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "images.txt"), []byte("docker.io/library/busybox:1.37.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	drill := &spec.Drill{Bundle: spec.Bundle{ImagesFile: "images.txt"}, Dir: dir}
	for _, online := range []bool{true, false} {
		r := &run{o: Options{Drill: drill, ProbeURL: DefaultProbeURL, AllowHosts: []string{"pypi.org"}, online: online}}
		if err := r.load(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := len(r.iso.AllowedHosts) > 0; got == online {
			t.Errorf("online=%v: allow-list loaded = %v", online, got)
		}
	}
	if calls["pypi.org"] != 1 {
		t.Errorf("pypi.org looked up %d times, want once (by the offline run only)", calls["pypi.org"])
	}
}
