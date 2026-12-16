# The gapdrill GitHub Action

Read this when you're adding gapdrill to a GitHub Actions workflow, testing a chart on
pull requests, or working out why a gapdrill job failed.

At a release tag the action runs these steps.

1. Downloads the gapdrill release it's referenced at.
2. Verifies the download's signature with cosign, and its checksum.
3. Runs `gapdrill run`.
4. Adds the report to the job summary.
5. Uploads the report directory as an artifact.

The Action exits with the drill's status: a failed operation, an invalid input
or a harness error fails the step. From v0.3.0, `fail-on: new` narrows that
to what a pull request changed (see "Comparing pull requests").

## A basic job

```yaml
name: offline
on:
  push:
    branches: [main]
  pull_request:

permissions:
  contents: read
  actions: read            # lets v0.3.0+ compare pull requests with the base branch

jobs:
  offline:
    runs-on: ubuntu-24.04  # GitHub's macOS runners have no Docker
    timeout-minutes: 45
    steps:
      - uses: actions/checkout@v7
        with:
          persist-credentials: false
      - uses: azure/setup-helm@v5
        with:
          version: v3.22.1
      - uses: gapdrill/gapdrill@v0.4.0
        with:
          drill: gapdrill.yaml
```

Check the repository's existing workflows for how it pins actions (tags or
commit SHAs), and follow the same convention.

## Inputs

| Input | Default | Meaning |
|---|---|---|
| `drill` | `gapdrill.yaml` | Path to the drill file |
| `report-dir` | `gapdrill-report` | Where the report is written |
| `args` | | Extra `gapdrill run` arguments, such as `--timeout 45m`, or `--control` to rerun a failed drill online and classify its failures (v0.5.0+). They're split on spaces, and quotes aren't interpreted. |
| `version` | the action's release | The gapdrill release to run, such as `v0.4.0` |
| `upload-report` | `true` | Upload the report directory as an artifact |
| `artifact-name` | `gapdrill-report` | The artifact's name. Give each drill its own. |
| `compare` | `true` | v0.3.0+. On pull requests, compare with the base branch's latest run (needs `actions: read`) |
| `comment` | `false` | v0.3.0+. Also keep a pull request comment with the comparison up to date (needs `pull-requests: write`) |
| `fail-on` | `any` | v0.3.0+. `new` fails a compared pull request only on new findings and newly failing operations |
| `attest` | `false` | v0.5.0+. After a passed drill, sign an in-toto attestation that the delivery passed it (actions/attest, Sigstore); needs `id-token: write` and `attestations: write` |
| `attest-subject` | | v0.5.0+. The file the attestation is about; an archive or package drill defaults to it, an image list drill needs it |
| `check` | `false` | v0.5.0+. `default` or `pairwise` runs `gapdrill check --configurations <value>` before the drill (see "Check before the drill") |

## Outputs

| Output | Value |
|---|---|
| `verdict` | `passed`, `failed`, `error` (the drill couldn't run) or `invalid` (bad input) |
| `exit-code` | The exit code of `gapdrill run` |
| `report` | The path to `report.json` |
| `new-findings` | v0.3.0+. `true` or `false` when the run was compared, and empty otherwise |
| `attestation-bundle` | v0.5.0+. Path to the signed attestation's Sigstore bundle, with `attest` |
| `attestation-url` | v0.5.0+. The attestation on GitHub, with `attest` |
| `check-exit-code` | v0.5.0+. With `check`: `0` every rendered image is in the bundle, `1` one isn't, `2` the charts couldn't be rendered |

To act on the outputs in a later step, give the action an `id`, add
`continue-on-error: true`, and read `steps.<id>.outputs.verdict`.

## Check before the drill

From v0.5.0, `check: default` or `check: pairwise` runs `gapdrill check`
before the drill. It renders the charts without a cluster and compares their
images with the bundle in seconds; `pairwise` also covers every pair of the
charts' feature switch settings and names the setting that brings in each
image. The Action:

- prints the result to the log and adds it to the job summary;
- writes `check.json` to the report directory, so it's uploaded with the
  report;
- still runs the drill, so the report has the full evidence;
- with `fail-on: any`, fails the job when the check finds a missing image or
  can't render the charts, even if the drill passed. With `fail-on: new`, the
  check only informs.

```yaml
      - uses: gapdrill/gapdrill@v0.5.0
        with:
          drill: gapdrill.yaml
          check: pairwise
```

## Comparing pull requests

From v0.3.0 the Action compares each pull request run with the base branch's
latest finished run of the same workflow and adds the new and fixed findings,
and any newly failing operations, to the job summary.

```yaml
permissions:
  contents: read
  actions: read            # download the base branch's report
  pull-requests: write     # only for comment: true
# ...
      - uses: gapdrill/gapdrill@v0.4.0
        with:
          drill: gapdrill.yaml
          fail-on: new
          comment: true
```

- **The workflow must also run on pushes to the base branch**, with the same
  `artifact-name`. Pull request runs never serve as a base. Cancelled and
  skipped runs are passed over.
- **`fail-on: new`** fails a compared pull request only on findings the base
  run didn't have and on operations that newly fail, so a project with known
  problems can adopt gapdrill without every pull request failing.
- **No base report** (the first run, an expired artifact, missing
  `actions: read`, no `gh` on the runner, or a base report of another drill):
  the Action writes a notice and gates on the drill's own result.
- **A drill that couldn't run (exit 2) always fails the job.**
- **`comment: true`** keeps one comment per `artifact-name` up to date. Pull
  requests from forks get a read-only token, so the Action warns and carries
  on.

With v0.2.0, compare two downloaded reports yourself:

```sh
gh run download "$BASE_RUN" --repo "$REPO" --name gapdrill-report --dir base-report
gh run download "$HEAD_RUN" --repo "$REPO" --name gapdrill-report --dir head-report
gapdrill compare base-report/report.json head-report/report.json
```

## More than one drill in a job

Give each step its own `report-dir` and `artifact-name`:

```yaml
      - uses: gapdrill/gapdrill@v0.4.0
        with:
          drill: drills/minimal.yaml
          report-dir: minimal-report
          artifact-name: gapdrill-minimal
      - uses: gapdrill/gapdrill@v0.4.0
        with:
          drill: drills/full.yaml
          report-dir: full-report
          artifact-name: gapdrill-full
```

## Choosing the ref

| `uses:` | What runs |
|---|---|
| `gapdrill/gapdrill@v0.4.0` | That release, after its signature and checksum are verified |
| `gapdrill/gapdrill@<commit SHA>` | A release at that commit, preferring a final tag. An untagged commit builds from source and needs Go 1.27 or later. |
| A branch, or `./` in gapdrill's own repo | gapdrill built from source. Add `actions/setup-go` before it. |

## Investigating a failed job

1. Read the job summary when a report was written. For input and setup
   errors, read the failing step's log.
2. For the full report:

   ```sh
   gh run download RUN_ID --repo OWNER/REPO --name gapdrill-report --dir gapdrill-report
   ```

3. Read it as in SKILL.md, under "Read the result".
4. Check the step's `verdict` output first. `error` or `invalid` means the
   harness or its input failed, not the release.
