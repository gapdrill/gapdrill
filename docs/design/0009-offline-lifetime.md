# 0009. Offline lifetime

## Problem

A release can pass every drill on the day it's installed and still stop at a
disconnected site months later, when a certificate expires that nothing at the
site can renew:

- Many charts render webhook and serving certificates with Helm's `genCA` and
  `genSignedCert`, often valid for a year. Nothing renews such a certificate
  but an upgrade of the release, and offline sites upgrade rarely. Linkerd,
  for example, documents a
  [365-day default](https://linkerd.io/2.16/tasks/rotating_webhooks_certificates/)
  for its webhook certificates.
- cert-manager renews certificates itself, but an ACME issuer needs its ACME
  server, usually on the internet.

This is software aging (Huang, Kintala, Kolettis and Fulton, *Software
Rejuvenation: Analysis, Module and Applications*, FTCS-25, 1995): the failure
comes from elapsed time, not from any one event, so no drill of a fresh
install shows it.

## Design

After the operations, while the cluster still exists, gapdrill reads every
certificate the release created. It counts only objects outside the cluster's
own namespaces that were created after isolation:

- PEM certificates in Secrets, under `tls.crt`, `ca.crt` and other `*.crt` or
  `*.pem` keys;
- the `caBundle` of each webhook in validating and mutating webhook
  configurations;
- the `caBundle` of APIServices.

The first certificate in each PEM bundle is read. Each certificate gets one of
four renewal classes:

| Class | How gapdrill tells | Limits the lifetime |
|---|---|---|
| `offline` | cert-manager manages it (`cert-manager.io/certificate-name`, or `cert-manager.io/inject-ca-from` for a CA bundle), and the Certificate's issuer is self-signed, a CA, or an ACME server inside the cluster | No |
| `needs-internet` | cert-manager manages it, and the issuer is an ACME server outside the cluster | Yes |
| `upgrade-only` | Helm rendered the object (`meta.helm.sh/release-name`, or `app.kubernetes.io/managed-by: Helm`), so only an upgrade replaces it | Yes |
| `unknown` | Anything else: a workload created it at runtime | No, but the report says so |

For a Secret cert-manager manages, only `tls.crt` counts. Its `ca.crt` is the
issuer's certificate, which is renewed with the issuer.

The **offline lifetime** runs from the end of the drill to the expiry of the
first certificate whose class limits it. `report.json` gets
`offlineLifetime`, with:

- `limitedBy` and `days`;
- `certificates`, sorted by expiry;
- `problems`, for anything that couldn't be read.

`report.md` gets a section and the run's summary one line.
`gapdrill verify-report --min-offline-lifetime 730d` (or a Go duration) makes
it a release gate. A report without the check, or with problems, fails that
gate.

## Why not wait for the certificates to expire

Moving the cluster's clock is unreliable in a shared container runtime: Linux
time namespaces don't cover `CLOCK_REALTIME`. Reading the certificates, and
the objects that renew them, gives the same answer at once.

## Limits

- `unknown` certificates may or may not be renewed; Kyverno's controller, for
  example, renews its own. gapdrill reports them and doesn't count them, so
  the lifetime never rests on a guess.
- A chart can keep a Helm-rendered certificate across upgrades with `lookup`,
  and then even an upgrade doesn't replace it. `upgrade-only` is the best case.
- Certificates in CRD conversion webhooks and in workload configuration other
  than Secrets aren't read yet.
