# Offline drill predicate, v1

Predicate type:
`https://github.com/gapdrill/gapdrill/blob/main/docs/attestation/offline-drill-v1.md`

An [in-toto](https://github.com/in-toto/attestation/blob/main/spec/v1/statement.md)
attestation with this predicate claims that its subjects passed a strict
gapdrill offline drill. The subjects are the delivery that was drilled: the
OCI archive or Zarf package, by default, or the files the attester named.
`gapdrill attest` writes the predicate, and only for a passed strict drill
whose isolation was verified from the node and from the pod network.

## Fields

| Field | Meaning |
|---|---|
| `drill` | The drill's `metadata.name` |
| `gapdrillVersion` | The gapdrill version that ran it |
| `verdict` | Always `passed` in an attestation `gapdrill attest` writes |
| `startedAt`, `finishedAt` | RFC 3339 times of the drill |
| `environment` | `nodeImage`, `platform` and `helm` of the drill cluster |
| `isolation` | `probeURL`, and whether the probe connected before isolation and failed after, from the node (`nodeReachableBefore`, `nodeVerified`) and from the pod network (`podReachableBefore`, `podVerified`). `registryOverride` (v0.7.0+) is set when the drill had no registry mirrors and served the bundle only under a site registry's name: `registry`, the chart values `set`, and the ones left out as `joined`. `allowedHosts` (v0.8.0+) is set when the drill let a site's allow-list through: each entry's `host`, `port` (absent for every port) and the `addresses` the cluster could reach for it. A verifier that expects a fully offline drill should reject a predicate that has it |
| `bundle` | `format` (`image list`, `OCI archive` or `Zarf package`), `archiveDigest` for an archive or package, and the bundle's `images` |
| `operations` | Each operation's `name`, `type` and `status` (`passed` or `skipped`) |
| `findings` | The number of findings of each kind; on a passed drill they are warnings |
| `chartImages` | When checked: whether the chart declares its images (`annotated`), and the used images it doesn't declare (`undeclared`) |
| `offlineLifetime` | When checked: `days` until `limitedBy` (a certificate) expires on `notAfter`, with its `renewal`; empty when nothing limits it |
| `report.sha256` | The SHA-256 of the complete `report.json` the predicate summarizes |

A verifier that needs more than the predicate holds can check the full report
against `report.sha256`.

## Verify an attestation offline

At a connected staging point, save the Sigstore trust root and carry it in
with the delivery and its attestation bundle:

```sh
gh attestation trusted-root > trusted_root.jsonl
```

At the site, with no internet:

```sh
gh attestation verify zarf-package-web-amd64-1.0.0.tar.zst \
  --repo OWNER/REPO \
  --bundle offline-drill.sigstore.json \
  --custom-trusted-root trusted_root.jsonl \
  --predicate-type https://github.com/gapdrill/gapdrill/blob/main/docs/attestation/offline-drill-v1.md \
  --signer-workflow OWNER/REPO/.github/workflows/release.yml
```

Add `--format json` to read the verified predicate, for example to require a
minimum `offlineLifetime.days`. The trust root has no expiry of its own, so
attestations signed before it was saved still verify. Refresh it whenever you
import new signed material, so that key revocations reach the site.
