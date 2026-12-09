# Demo

A small chart with two bugs that only show up offline. Both are common in
real charts.

| Bug | Where | Why an online test misses it |
|---|---|---|
| The post-install hook runs `pip install requests` | `chart/templates/post-install-job.yaml` | Every image is in the bundle; the hook needs PyPI, not an image. |
| The cleanup CronJob uses `busybox:1.37.0`, which isn't in `images.txt` | `chart/values.yaml` | Nothing pulls it until the job runs. |

Run the failing drill (about three minutes, most of it creating the cluster):

```sh
gapdrill run -f gapdrill.yaml
```

It reports `install` failing because the hook looked up `pypi.org`, and
`scheduled-cleanup` failing because `busybox:1.37.0` isn't in the bundle.
`chart-tests` passes. The chart's `helm.sh/images` annotation misses the same
image, and the report's "Images the chart declares" section says so. Its web
certificate, generated with `genSignedCert`, is valid for a year and only an
upgrade replaces it, so the report's offline lifetime is about 365 days.

Then run the fixed drill:

```sh
gapdrill run -f gapdrill-fixed.yaml
```

It adds the image to the bundle, and `values-fixed.yaml` makes the hook use
Python's standard library instead of installing a package. Every operation
passes.

## Without a drill file

gapdrill finds the CronJob and the chart's tests on its own:

```sh
gapdrill run --chart ./chart --images images.txt --name demo
```

It reports the same two bugs, with `cronjobs/demo-cleanup` as the operation
it found. Each failure comes with the likely fix: add `busybox:1.37.0` to the
bundle's image list, and install Python packages when the image is built or
point pip at a package mirror inside the site.
