// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/gapdrill/gapdrill/internal/dnsmon"
	"github.com/gapdrill/gapdrill/internal/lockdown"
	"github.com/gapdrill/gapdrill/internal/report"
)

// lookupNetIP resolves a host name from the machine gapdrill runs on. Tests
// replace it.
var lookupNetIP = net.DefaultResolver.LookupNetIP

// loadAllowList resolves the allow-list's names as the drill begins, pins
// each to those addresses, and checks that the probe stays cut off. The
// resolution happens once, so the addresses CoreDNS answers with are the
// ones the egress rules let through.
func (r *run) loadAllowList(ctx context.Context) error {
	resolved := map[string][]netip.Addr{}
	for _, entry := range r.o.AllowHosts {
		a, err := lockdown.ParseAllowance(entry)
		if err != nil {
			return fmt.Errorf("invalid allow-list: %w", err)
		}
		host := report.AllowedHost{Host: a.Host(), Port: int(a.Port)}
		prefixes := []netip.Prefix{a.Prefix}
		if a.Name != "" {
			addrs, ok := resolved[a.Name]
			if !ok {
				if addrs, err = resolve(ctx, a.Name); err != nil {
					return err
				}
				resolved[a.Name] = addrs
				r.pins = append(r.pins, dnsmon.Pin{Name: a.Name, Addrs: addrs})
			}
			prefixes = prefixes[:0]
			for _, addr := range addrs {
				prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
			}
		}
		for _, p := range prefixes {
			r.allowed = append(r.allowed, lockdown.Destination{Prefix: p, Port: a.Port})
			host.Addresses = append(host.Addresses, lockdown.Allowance{Prefix: p}.Host())
		}
		r.iso.AllowedHosts = append(r.iso.AllowedHosts, host)
	}
	return r.checkProbeCutOff(ctx)
}

// resolve returns a name's addresses, unmapped, sorted and without
// duplicates.
func resolve(ctx context.Context, name string) ([]netip.Addr, error) {
	found, err := lookupNetIP(ctx, "ip", name)
	if err != nil {
		return nil, fmt.Errorf("allow-list: %s doesn't resolve from this machine, so the drill can't pin its addresses: %w", name, err)
	}
	addrs := make([]netip.Addr, 0, len(found))
	for _, a := range found {
		addrs = append(addrs, a.Unmap().WithZone(""))
	}
	slices.SortFunc(addrs, netip.Addr.Compare)
	addrs = slices.Compact(addrs)
	if len(addrs) == 0 {
		return nil, fmt.Errorf("allow-list: %s resolves to no addresses", name)
	}
	return addrs, nil
}

// checkProbeCutOff fails when the allow-list lets the probe through: the
// drill could then no longer show that everything else is cut off.
func (r *run) checkProbeCutOff(ctx context.Context) error {
	u, err := url.Parse(r.o.ProbeURL)
	if err != nil || u.Hostname() == "" {
		return fmt.Errorf("invalid --probe-url %q", r.o.ProbeURL)
	}
	port := probePort(u)
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	conflict := func(why string) error {
		return fmt.Errorf("the allow-list lets the probe %s through (%s), so the drill couldn't show that everything else is cut off. Allow less, or pass --probe-url with a host the site doesn't allow", r.o.ProbeURL, why)
	}
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a}
	} else {
		for _, pin := range r.pins {
			if pin.Name == host {
				return conflict(host + " is allowed")
			}
		}
		// A probe name that doesn't resolve can't be let through.
		addrs, _ = lookupNetIP(ctx, "ip", host)
	}
	for _, a := range addrs {
		for _, d := range r.allowed {
			if d.Covers(a, port) {
				return conflict(fmt.Sprintf("%s, port %d, is allowed", a.Unmap(), port))
			}
		}
	}
	return nil
}

// probePort is the port the probe connects to.
func probePort(u *url.URL) uint16 {
	if p, err := strconv.ParseUint(u.Port(), 10, 16); err == nil {
		return uint16(p)
	}
	if u.Scheme == "http" {
		return 80
	}
	return 443
}
