# Field tests

The [field-tests workflow](../../.github/workflows/field-tests.yml) drills
widely used published charts offline every Monday, and on demand. For each
chart in [charts.json](charts.json), [drill.sh](drill.sh) runs two drills of
the chart's latest stable version:

1. **A learn run.** It lists every image the release pulls and every outside
   host it looks up. It also compares the chart's image annotation
   (`helm.sh/images` or `artifacthub.io/images`) with the images the release
   used.
2. **A strict run with exactly the learned images.** It shows whether the
   release works offline when its images are all there.

The summary job turns the results into one Markdown page in the run's
summary and the `field-tests-summary` artifact. Each chart's reports are in a
`field-<name>` artifact.

**Check every result by hand before reporting it upstream.** A chart can fail
on kind for reasons unrelated to being offline, for example a storage driver
that needs the host. When a finding holds up, report it to the chart's
maintainers with the drill that reproduces it.

## Add a chart

Add an entry to `charts.json`:

```json
{"name": "my-chart", "repo": "https://charts.example.org", "chart": "my-chart", "set": ["key=value"]}
```

- `name` names the drill and the release. Use a lowercase DNS label.
- `repo` and `chart` are the Helm repository and the chart name.
- `set` is optional: the values the chart needs to install on a single-node
  kind cluster.

When a chart documents an offline mode, add a second entry named
`<name>-offline` with the values that mode needs, and keep the first. The
pair shows whether the default values work offline and whether the offline
mode does. kubescape is an example: by default its vulnerability scanner
downloads the Grype database, and `grypeOfflineDB.enabled=true` serves the
database from an image inside the cluster instead.

Leave out charts that need what kind can't provide, such as a CNI plugin or
a kernel module.
