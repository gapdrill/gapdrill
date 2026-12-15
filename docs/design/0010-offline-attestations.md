# 0010. Attestations a disconnected site can verify offline

## Problem

A drill's evidence lives in the vendor's CI. The site that receives the
delivery can't see that CI, and often has no internet at all. It has to take
"we tested this offline" on trust, and it can't tell whether the bundle in its
hands is the one that was tested.

## Design

- **The claim.** `gapdrill attest REPORT` writes the predicate of an in-toto
  attestation ([predicate spec](../attestation/offline-drill-v1.md)). The
  predicate summarizes the evidence: the verdict, the node and pod isolation
  proof, the operations, the findings, the image annotation check and the
  offline lifetime. It also carries the SHA-256 of the full report, so the
  report itself can be checked against it.
- **What it's about.** The subjects are the delivery. An OCI archive or Zarf
  package drill defaults to the archive's digest, and named subjects must
  include it, so a different file can't be attested by mistake. An image list
  drill names its subjects.
- **Only passing evidence.** It refuses a failed drill (exit 1). It refuses a
  report that can't establish a strict offline run (exit 2): a learn run,
  unverified isolation from the node or the pod network, or a drill that
  couldn't run. These are the conditions `verify-report` applies.
- **Signing.** The GitHub Action's `attest` input signs the predicate with
  [actions/attest](https://github.com/actions/attest), which uses Sigstore
  with the workflow's OIDC identity, so there's no key to manage. The
  attestation is stored on GitHub, and its bundle is kept with the report.
  Outside GitHub, `cosign attest-blob` signs the same predicate.
- **Verifying offline.** The Sigstore bundle carries its certificate and its
  transparency log inclusion proof. With a trust root saved at a connected
  staging point (`gh attestation trusted-root`), `gh attestation verify
  --bundle … --custom-trusted-root …` verifies it with no network. The e2e
  workflow proves that: it verifies the attestation it just signed inside
  `unshare --net`, a network namespace with nothing but loopback.

## Alternatives considered

- **Signing the report.** A report is large and changes shape between
  versions. A versioned predicate is a stable claim, and the report stays
  available through its digest.
- **A gapdrill signing key.** That's a key to protect and distribute. Keyless
  Sigstore signing ties the claim to the workflow that ran the drill.

## Limits

- `gh attestation verify` offline is beta in the GitHub CLI.
- A trust root saved once doesn't learn about later key revocations; the site
  should refresh it with each delivery.
