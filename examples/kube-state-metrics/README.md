# Test an offline kube-state-metrics delivery

The Prometheus community's kube-state-metrics chart can run with one image in
its default configuration. Enabling its optional RBAC proxy adds a second
image. These two drills test the same delivery against both configurations.
The first also reads a live Kubernetes namespace metric from the service.

## Prepare the chart and image delivery

Start at the gapdrill repository root on a Linux amd64 host with Docker, Helm,
kubectl, git, skopeo, jq and the gapdrill build that includes `verify-report`.
The following commands use the network to prepare the inputs. The chart is
version 9.1.0 and the application is v2.20.0.

```sh
work=$(mktemp -d)
cp examples/kube-state-metrics/*.yaml "$work/"
cd "$work"
git init -q upstream
git -C upstream sparse-checkout set charts/kube-state-metrics
git -C upstream fetch --depth=1 https://github.com/prometheus-community/helm-charts.git \
  74def3ae32a69d70d3c579dc56dfcf831cfebec9
git -C upstream checkout -q --detach FETCH_HEAD

image=registry.k8s.io/kube-state-metrics/kube-state-metrics:v2.20.0
skopeo --override-os linux --override-arch amd64 copy "docker://$image" oci:layout:release
jq --arg ref "$image" '.manifests[0].annotations["org.opencontainers.image.ref.name"] = $ref' \
  layout/index.json > layout/index.new
mv layout/index.new layout/index.json
tar -cf images.tar -C layout oci-layout index.json blobs
pin="sha256:$(sha256sum images.tar | cut -d ' ' -f 1)"
```

The annotation records the image name Kubernetes will pull. The digest identifies
the exact tar used in both runs. In release CI, supply the expected digest from
the approved delivery record.

## Exercise the default configuration

```sh
gapdrill run -f default.yaml --archive-digest "$pin" --report-dir reports/default
gapdrill verify-report reports/default/report.json --archive-digest "$pin" \
  --require-operation install --require-operation read-namespace-metrics
```

Both commands should exit 0. The second operation reads the service through the
Kubernetes API and checks for a `kube_namespace_status_phase` sample. This
exercises the application's ability to observe namespace state after isolation.

## Enable the optional proxy with the same delivery

```sh
gapdrill run -f rbac-proxy.yaml --archive-digest "$pin" --report-dir reports/rbac-proxy
gapdrill verify-report reports/rbac-proxy/report.json --archive-digest "$pin" --require-operation install
jq -r '.operations[] | select(.name == "install") | .findings[] | select(.kind == "missing-image") | .image' \
  reports/rbac-proxy/report.json
```

The run and the gate should each exit 1. The install finding identifies
`quay.io/brancz/kube-rbac-proxy:v0.23.1`. A team shipping this configuration
must include that image in its delivery and repeat the drill with the new digest.
