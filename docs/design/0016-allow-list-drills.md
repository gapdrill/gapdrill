# 0016. Allow-list drills

## Problem

Few disconnected sites have no network at all. Many let a handful of hosts
through their firewall: an internal package mirror, a license server, a
vendor's update host. A release that works offline can still fail there,
because it looks up a host that isn't on the list, or uses an address the
list doesn't cover. A drill with everything cut off can't tell a release
that needs only `pypi.org` from one that needs nothing, and a drill online
can't tell it from one that needs ten hosts.

This is the allow-list half of
[idea 6](../ideas.md#6-restricted-networks-proxies-and-allow-lists), and the
step that [idea 17](../ideas.md#17-the-smallest-allow-list), the smallest
allow-list, builds on.

## Design

`gapdrill run --allow-host ENTRY` (repeatable, or comma-separated) drills on
a network like the site's. An entry is a host name, an address or an address
range, each optionally with a port: `pypi.org:443`, `10.20.0.0/16`,
`[2001:db8::1]:53`.

### Names resolve once, to fixed addresses

A site's firewall usually allows names, but packets carry addresses. The
runner resolves each allowed name once, from the machine it runs on, before
the cluster starts. Then:

- **CoreDNS** answers the name's A and AAAA queries with exactly those
  addresses, from a `template` that matches only that name. Other types of
  record for it get an empty answer, since the name exists. Names below it,
  such as `files.pypi.org` under `pypi.org`, still get NXDOMAIN: the site
  allowed one host, not a domain.
- **The egress rules** let those addresses through, on the entry's port if
  it has one (TCP and UDP), and nothing else outside. They come after the
  rule that rejects the Docker network's gateway, so no range can let the
  host machine through.

Resolving once keeps the two in step. A CDN name that resolves to different
addresses a minute later still works for the whole drill, because pods only
ever see the pinned ones. The `hosts` plugin can't pin: it answers SERVFAIL,
not NXDOMAIN, for names it doesn't know, which would change how clients fail.
This configuration was checked against CoreDNS 1.13.1.

Address entries need no DNS. They only add egress rules.

### The probe must stay cut off

Verification still fetches the probe URL from a node and from a pod network,
and expects it to fail. If the allow-list covers the probe, by name, by
address or by range, with its port, the drill stops before a cluster starts:
it could no longer show that everything else is cut off. The user allows
less, or picks another `--probe-url`.

### The report

- `isolation.allowedHosts` lists each entry: `host`, `port` (absent for every
  port), the `addresses` let through, and `lookedUpBy`, the workloads that
  looked the name up and how often.
- Lookups of allowed names aren't findings. Lookups of every other name,
  including names below an allowed one, still are.
- `report.md` gets an "Allowed hosts" table, and names the allowed names
  nothing looked up: operations the drill didn't run may need them, and if
  nothing does, the allow-list can do without them. The outcome line starts
  with "Allow-list ·".
- `egress.cdx.json` lists the allowed hosts the release looked up, with the
  property `gapdrill:allowed`, next to the blocked ones. A security review
  gets both halves: what the release reached, and what it tried to.
- The `offline-drill/v1` attestation predicate gains `isolation.allowedHosts`
  (host, port, addresses), so a verifier sees what the drill let through.
- `gapdrill verify-report` fails a report from an allow-list drill unless
  `--allow-host` lists every entry the drill let through. A gate then states
  what the site allows, and a report from a looser drill can't pass a gate
  for a site that allows less.

### With --learn and --control

A learn run with an allow-list lets the pods reach the allowed hosts too; its
nodes are online anyway. The online control run cuts nothing off, so it
ignores the allow-list.

## Alternatives considered

- **Forward allowed names to an upstream resolver.** The answers could then
  differ from the addresses the egress rules allow, and a pod would fail in
  a way no site fails. Pinning avoids the race.
- **Allow domains with wildcards.** No address can be pinned for names
  nobody has looked up yet, and a wildcard needs DNS-aware filtering that
  iptables doesn't have. Sites that allow domains usually do it in a proxy,
  which is idea 6's other half.
- **Let the site's own DNS answer.** Only the drill's machine knows where it
  runs. The allow-list names hosts; where they resolve is the machine's
  business, and the report records the addresses it used.

## Limits

- Addresses come from the machine gapdrill runs on. A site whose DNS answers
  differently, for example with an internal address for a mirror, should
  allow the address or range instead of the name.
- Pods with `hostNetwork` resolve names through the node, not CoreDNS, and may
  get addresses the rules don't allow.
- The drill sees lookups, not connections. An allowed name that was looked up
  was probably used; an address entry's use isn't recorded.
- Proxies aren't drilled yet.
