// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package lockdown

import (
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// Allowance is one entry of a site's allow-list: a host name or an address
// range, optionally limited to one port.
type Allowance struct {
	// Name is the host name, lowercase and without a trailing dot, or ""
	// for an address entry.
	Name string
	// Prefix is the address range of an address entry. A single address is
	// a full-length prefix.
	Prefix netip.Prefix
	// Port limits the entry to one TCP and UDP port. Zero allows every port.
	Port uint16
}

// ParseAllowance reads an allow-list entry: HOST, HOST:PORT, ADDRESS,
// ADDRESS:PORT, [IPv6]:PORT, or an address range such as 10.0.0.0/8, with
// or without :PORT for IPv4.
func ParseAllowance(s string) (Allowance, error) {
	entry := strings.TrimSpace(s)
	if entry == "" {
		return Allowance{}, fmt.Errorf("empty allow-list entry")
	}
	var a Allowance
	host := entry
	if h, p, err := net.SplitHostPort(entry); err == nil {
		port, err := strconv.ParseUint(p, 10, 16)
		if err != nil || port == 0 {
			return Allowance{}, fmt.Errorf("allow-list entry %q: the port must be a number from 1 to 65535", entry)
		}
		host, a.Port = h, uint16(port)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return Allowance{}, fmt.Errorf("allow-list entry %q: an address can't have a zone", entry)
		}
		a.Prefix = netip.PrefixFrom(addr.Unmap(), addr.Unmap().BitLen())
		return a, nil
	}
	if p, err := netip.ParsePrefix(host); err == nil {
		if p.Addr().Is4In6() {
			return Allowance{}, fmt.Errorf("allow-list entry %q: write an IPv4 range as 10.0.0.0/8", entry)
		}
		a.Prefix = p.Masked()
		return a, nil
	}
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	if err := validName(name); err != nil {
		return Allowance{}, fmt.Errorf("allow-list entry %q: %w", entry, err)
	}
	a.Name = name
	return a, nil
}

// validName accepts a DNS host name with at least two labels, outside the
// cluster's own domain. Wildcards aren't names a drill can pin addresses for.
func validName(name string) error {
	switch {
	case strings.Contains(name, "*"):
		return fmt.Errorf("wildcards aren't supported: list each host name")
	case !strings.Contains(name, "."):
		return fmt.Errorf("a host name needs a domain, such as pypi.org")
	case name == "cluster.local" || strings.HasSuffix(name, ".cluster.local"):
		return fmt.Errorf("names in the cluster domain always resolve")
	case len(name) > 253:
		return fmt.Errorf("the name is longer than 253 characters")
	}
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return fmt.Errorf("%q isn't a valid host name", name)
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
				return fmt.Errorf("%q isn't a valid host name", name)
			}
		}
	}
	return nil
}

// Host returns the entry without its port: the name, the address, or the
// address range.
func (a Allowance) Host() string {
	switch {
	case a.Name != "":
		return a.Name
	case a.Prefix.IsSingleIP():
		return a.Prefix.Addr().String()
	default:
		return a.Prefix.String()
	}
}

// String returns the entry in the form ParseAllowance reads.
func (a Allowance) String() string {
	host := a.Host()
	if a.Port == 0 {
		return host
	}
	if a.Prefix.Addr().Is6() { // a name's prefix is the zero value
		return "[" + host + "]:" + strconv.Itoa(int(a.Port))
	}
	return host + ":" + strconv.Itoa(int(a.Port))
}

// Destination is traffic the egress rules let through: an address range,
// and optionally one TCP and UDP port.
type Destination struct {
	Prefix netip.Prefix
	Port   uint16
}

// Covers reports whether traffic to addr and port passes d.
func (d Destination) Covers(addr netip.Addr, port uint16) bool {
	return d.Prefix.Contains(addr.Unmap()) && (d.Port == 0 || d.Port == port)
}
