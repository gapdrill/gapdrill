// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

// Package runner orchestrates a drill: prepare, isolate, verify, run the
// operations, report and clean up.
package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/kind/pkg/apis/config/defaults"

	"github.com/gapdrill/gapdrill/internal/check"
	"github.com/gapdrill/gapdrill/internal/cluster"
	"github.com/gapdrill/gapdrill/internal/dnsmon"
	"github.com/gapdrill/gapdrill/internal/docker"
	"github.com/gapdrill/gapdrill/internal/lockdown"
	"github.com/gapdrill/gapdrill/internal/mirror"
	"github.com/gapdrill/gapdrill/internal/observe"
	"github.com/gapdrill/gapdrill/internal/registry"
	"github.com/gapdrill/gapdrill/internal/report"
	"github.com/gapdrill/gapdrill/internal/spec"
	"github.com/gapdrill/gapdrill/internal/version"
)

// Exit codes. They separate "the release failed" from "the drill couldn't
// run", so CI never mistakes one for the other.
const (
	ExitPassed = 0
	ExitFailed = 1
	ExitError  = 2
	ExitUsage  = 3
)

// DefaultProbeURL is fetched from the nodes before and after isolation.
const DefaultProbeURL = "https://1.1.1.1"

const (
	namePrefix = "gapdrill-"
	runLabel   = "io.gapdrill.run"
)

// Options configure a drill run.
type Options struct {
	DrillPath string
	// ArchiveDigest is the expected digest supplied by the caller.
	ArchiveDigest string
	// Drill, when set, is run instead of the drill at DrillPath: it's how
	// `gapdrill run --chart` runs a drill built from flags.
	Drill     *spec.Drill
	ReportDir string
	// Keep leaves the cluster running for debugging.
	Keep     bool
	Timeout  time.Duration
	ProbeURL string
	Verbose  bool
	// Learn lets the nodes pull images the bundle lacks from their own
	// registries, keeping the pods offline, and lists every image the
	// release pulled in images.learned.txt.
	Learn bool
	// Control runs the drill again when it fails, on a fresh cluster that
	// can reach the internet, and reports which failures happen only
	// offline. Its report goes to the control directory of the report.
	Control bool
	// RegistryOverride drills the way a site without registry mirrors
	// installs: the nodes get no mirrors, the bundle is served only under the
	// site registry's name, and the charts' registry values, the named ones
	// or with "auto" every one gapdrill check finds, point at it.
	RegistryOverride []string
	// AllowHosts is a site's allow-list, in the form lockdown.ParseAllowance
	// reads: host names, addresses and address ranges, each optionally with
	// a port, that the cluster can still reach.
	AllowHosts []string
	// online runs the drill without cutting anything off: the control run.
	online bool
	// Stdout receives the final summary; Stderr receives progress.
	Stdout, Stderr io.Writer
}

type run struct {
	o Options
	p *progress

	drill   *spec.Drill
	images  []mirror.Image
	archive *registry.Archive
	helmBin string

	id, name   string
	tmpDir     string
	docker     *docker.Client
	networkUp  bool
	cluster    *cluster.Cluster
	registry   *registry.Registry
	cs         kubernetes.Interface
	dyn        dynamic.Interface
	obs        *observe.Observer
	isolatedAt time.Time

	started       time.Time
	env           report.Environment
	iso           report.Isolation
	runs          []report.OperationRun
	searchDomains []string
	// bundleDigests maps each bundle image to its digest in the bundle
	// registry; pulled lists the references nodes pulled from it.
	bundleDigests map[string]string
	pulled        []string
	// imagesBefore lists the nodes' images before the operations, in a learn
	// run; learned lists the ones pulled since.
	imagesBefore []string
	learned      []string
	// lifetime is what the release's certificates allow, read before the
	// cluster goes.
	lifetime *report.OfflineLifetime
	// override holds the values of a registry override drill. siteImages
	// maps each reference the site registry serves to its bundle image, and
	// siteRepos each repository it serves to the bundle's.
	override   map[string]string
	siteImages map[string]string
	siteRepos  map[string]string
	// bundleWarnings are recorded while the bundle is copied, alongside the
	// cluster's creation, and reported once both are done.
	bundleWarnings []string
	// allowed is what an allow-list drill's egress rules let through, and
	// pins the names CoreDNS answers with the addresses they had as the
	// drill began.
	allowed []lockdown.Destination
	pins    []dnsmon.Pin
}

// controlDir is where an online control run writes its report, inside the
// report directory.
const controlDir = "control"

// Run runs a drill and returns the process exit code.
func Run(ctx context.Context, o Options) int {
	_, code, _ := execute(ctx, o)
	return code
}

// execute runs a drill and returns its report and the process exit code.
// When the drill couldn't be loaded, the report is nil and the error says
// why.
func execute(ctx context.Context, o Options) (*report.Report, int, error) {
	if o.ProbeURL == "" {
		o.ProbeURL = DefaultProbeURL
	}
	r := &run{o: o, p: newProgress(o.Stderr, o.Verbose), started: time.Now()}
	runCtx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	err := r.load(runCtx)
	if r.archive != nil {
		defer r.archive.Close()
	}
	if err != nil {
		r.p.errorf("%v", err)
		if runCtx.Err() != nil {
			return nil, ExitError, err
		}
		return nil, ExitUsage, err
	}
	r.p.header(r.drill, len(r.images))

	harnessErr := r.drillPhases(runCtx)
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		harnessErr = fmt.Errorf("the drill didn't finish within %s", o.Timeout)
	}
	cancel()

	r.collect()
	rep := r.buildReport(harnessErr)
	// The cluster goes first, so a control run never doubles what the
	// machine holds.
	r.teardown()
	if o.Control && rep.Verdict == report.Failed {
		rep.Control = r.control(ctx, rep)
	}
	paths, writeErr := r.writeReport(rep)

	r.p.summary(o.Stdout, rep, paths)
	if writeErr != nil {
		r.p.errorf("write report: %v", writeErr)
		return rep, ExitError, nil
	}
	switch rep.Verdict {
	case report.Passed:
		return rep, ExitPassed, nil
	case report.Failed:
		return rep, ExitFailed, nil
	default:
		return rep, ExitError, nil
	}
}

// control runs the drill again on a fresh cluster that can reach the
// internet, and classifies the operations that failed offline by how they
// did online.
func (r *run) control(ctx context.Context, offline *report.Report) *report.Control {
	o := r.o
	o.Control, o.online, o.Keep = false, true, false
	o.ReportDir = filepath.Join(r.o.ReportDir, controlDir)
	o.Stdout = io.Discard
	r.p.printf("\nOnline control run: the drill failed offline, so it runs again on a fresh cluster that can reach the internet.\n")
	online, _, _ := execute(ctx, o)
	if online == nil {
		online = &report.Report{Verdict: report.Errored, Error: "the drill couldn't be loaded again"}
	}
	return report.CompareControl(offline, online, controlDir+"/report.json")
}

// Validate checks the drill and its image source without starting a cluster.
func Validate(ctx context.Context, path, archiveDigest string) (*spec.Drill, []mirror.Image, error) {
	d, err := spec.Load(path)
	if err != nil {
		return nil, nil, err
	}
	images, archive, err := loadBundle(ctx, d, archiveDigest)
	if archive != nil {
		archive.Close()
	}
	return d, images, err
}

// LoadBundle returns the drill's bundle images, checking an archive or
// package and its digest the way a run does, without starting anything.
func LoadBundle(ctx context.Context, d *spec.Drill, suppliedDigest string) ([]mirror.Image, error) {
	images, archive, err := loadBundle(ctx, d, suppliedDigest)
	if archive != nil {
		archive.Close()
	}
	return images, err
}

// KubeVersion returns the Kubernetes version the drill's cluster runs: the
// tag of its node image.
func KubeVersion(d *spec.Drill) string {
	image := d.Cluster.NodeImage
	if image == "" {
		image = defaults.Image
	}
	image, _, _ = strings.Cut(image, "@")
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		return image[i+1:]
	}
	return ""
}

func loadBundle(ctx context.Context, d *spec.Drill, suppliedDigest string) ([]mirror.Image, *registry.Archive, error) {
	digest, err := d.Bundle.ExpectedArchiveDigest(suppliedDigest)
	if err != nil {
		return nil, nil, fmt.Errorf("bundle.archiveDigest: %w", err)
	}
	if d.Bundle.OCIArchive != "" {
		archive, err := registry.OpenArchive(ctx, d.Path(d.Bundle.OCIArchive), digest)
		if err != nil {
			return nil, nil, fmt.Errorf("bundle.ociArchive: %w", err)
		}
		return archive.Images, archive, nil
	}
	if d.Bundle.ZarfPackage != "" {
		archive, err := registry.OpenZarfPackage(ctx, d.Path(d.Bundle.ZarfPackage), digest)
		if err != nil {
			return nil, nil, fmt.Errorf("bundle.zarfPackage: %w", err)
		}
		return archive.Images, archive, nil
	}
	refs, err := d.BundleImages()
	if err != nil {
		return nil, nil, err
	}
	images := make([]mirror.Image, 0, len(refs))
	for _, ref := range refs {
		img, err := mirror.Parse(ref)
		if err != nil {
			return nil, nil, fmt.Errorf("bundle: %w", err)
		}
		images = append(images, img)
	}
	return images, nil, nil
}

func (r *run) load(ctx context.Context) error {
	d := r.o.Drill
	var err error
	if d == nil {
		d, err = spec.Load(r.o.DrillPath)
		if err != nil {
			return fmt.Errorf("invalid drill: %w", err)
		}
	}
	r.drill = d
	r.images, r.archive, err = loadBundle(ctx, d, r.o.ArchiveDigest)
	if err != nil {
		return fmt.Errorf("invalid drill: %w", err)
	}
	for _, op := range d.Operations {
		if op.HelmInstall != nil || op.HelmUpgrade != nil || op.HelmRollback != nil || op.HelmTest != nil {
			if r.helmBin, err = exec.LookPath("helm"); err != nil {
				return errors.New("helm isn't on PATH, and the drill has Helm operations")
			}
			break
		}
	}
	if len(r.o.AllowHosts) > 0 && !r.o.online {
		if err := r.loadAllowList(ctx); err != nil {
			return err
		}
	}
	if len(r.o.RegistryOverride) > 0 {
		return r.loadOverride(ctx)
	}
	return nil
}

// loadOverride finds the values of a registry override drill the way
// gapdrill check does, rendering the charts with them.
func (r *run) loadOverride(ctx context.Context) error {
	if r.helmBin == "" {
		var err error
		if r.helmBin, err = exec.LookPath("helm"); err != nil {
			return errors.New("helm isn't on PATH, and a registry override renders the charts to find their values")
		}
	}
	res, err := check.Run(ctx, check.Input{
		Drill: r.drill, Bundle: r.images, HelmBin: r.helmBin, KubeVersion: KubeVersion(r.drill), RegistryOverride: r.o.RegistryOverride,
	})
	if err != nil {
		return fmt.Errorf("registry override: %w", err)
	}
	o := res.Override
	if o.Error != "" {
		return fmt.Errorf("registry override: the charts don't render with the override: %s", o.Error)
	}
	r.override = map[string]string{}
	for _, kv := range o.Set {
		k, v, _ := strings.Cut(kv, "=")
		r.override[k] = v
	}
	r.iso.RegistryOverride = &report.RegistryOverride{Registry: o.Registry, Set: o.Set, Joined: o.Joined}
	return nil
}

// drillPhases runs everything up to and including the operations. An error
// means the drill itself couldn't run.
func (r *run) drillPhases(ctx context.Context) error {
	var err error
	if r.docker, err = docker.New(ctx); err != nil {
		return err
	}
	r.id = randomID()
	r.name = namePrefix + r.id
	if r.tmpDir, err = os.MkdirTemp("", r.name+"-"); err != nil {
		return err
	}
	if err := r.describeEnvironment(ctx); err != nil {
		return err
	}

	r.p.step("Creating an isolated network")
	if _, err := r.docker.Run(ctx, "network", "create", "--label", runLabel+"="+r.id, r.name); err != nil {
		return err
	}
	r.networkUp = true

	r.p.step("Copying %d bundle image%s and creating the cluster", len(r.images), plural(len(r.images)))
	if err := r.prepare(ctx); err != nil {
		return err
	}

	r.p.step("Cutting the cluster off the internet")
	if err := r.isolate(ctx); err != nil {
		return err
	}

	r.p.step("Verifying the cluster is offline")
	if err := r.verify(ctx); err != nil {
		return err
	}

	r.p.step("Running %d operation%s", len(r.drill.Operations), plural(len(r.drill.Operations)))
	return r.operations(ctx)
}

func (r *run) describeEnvironment(ctx context.Context) error {
	arch, err := r.docker.Architecture(ctx)
	if err != nil {
		return err
	}
	r.env.Platform = "linux/" + arch
	image := r.drill.Cluster.NodeImage
	if image == "" {
		image = defaults.Image
	}
	r.env.NodeImage, _, _ = strings.Cut(image, "@")
	if r.helmBin != "" {
		out, err := exec.CommandContext(ctx, r.helmBin, "version", "--short").Output()
		if err == nil {
			r.env.Helm, _, _ = strings.Cut(strings.TrimSpace(string(out)), "+")
		}
	}
	return nil
}

func (r *run) buildReport(harnessErr error) *report.Report {
	bundle := make([]string, len(r.images))
	for i, img := range r.images {
		bundle[i] = img.String()
	}
	in := report.Input{
		Drill:         r.drill.Metadata.Name,
		Version:       version.String(),
		Started:       r.started,
		Finished:      time.Now(),
		Environment:   r.env,
		Isolation:     r.iso,
		Bundle:        bundle,
		Operations:    r.runs,
		SearchDomains: r.searchDomains,
		HarnessError:  harnessErr,
		Pulled:        r.pulled,
		BundleDigests: r.bundleDigests,
		LearnedPulled: r.learned,
		SiteImages:    r.siteImages,
	}
	if r.obs != nil {
		in.Evidence = r.attributedEvidence()
	}
	rep := report.Build(in)
	if harnessErr == nil && r.obs != nil && rep.RanCount() > 0 {
		rep.ChartImages = r.chartImages()
		rep.OfflineLifetime = r.lifetime
	}
	if r.archive != nil {
		rep.Bundle.ArchiveDigest = r.archive.Digest
		rep.Bundle.ArchiveFormat = r.archive.Format.Kind
	}
	return rep
}

func (r *run) writeReport(rep *report.Report) ([]string, error) {
	if err := os.MkdirAll(r.o.ReportDir, 0o755); err != nil {
		return nil, err
	}
	js, err := rep.JSON()
	if err != nil {
		return nil, err
	}
	md := rep.Markdown()
	mdPath := filepath.Join(r.o.ReportDir, "report.md")
	jsPath := filepath.Join(r.o.ReportDir, "report.json")
	if err := os.WriteFile(mdPath, []byte(md), 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(jsPath, js, 0o644); err != nil {
		return nil, err
	}
	paths := []string{mdPath, jsPath}
	// A drill that couldn't run observed nothing, and an empty inventory would
	// wrongly say the release contacts nothing.
	if rep.Verdict != report.Errored {
		bom, err := rep.EgressBOM("urn:uuid:" + uuidV4())
		if err != nil {
			return nil, err
		}
		bomPath := filepath.Join(r.o.ReportDir, "egress.cdx.json")
		if err := os.WriteFile(bomPath, bom, 0o644); err != nil {
			return nil, err
		}
		paths = append(paths, bomPath)
	}
	if c := rep.ChartImages; c != nil && len(c.Used) > 0 {
		chartPath := filepath.Join(r.o.ReportDir, "chart-images.yaml")
		if err := os.WriteFile(chartPath, c.File(rep.Drill, rep.GapdrillVersion), 0o644); err != nil {
			return nil, err
		}
		paths = append(paths, chartPath)
	}
	if len(rep.Learned) > 0 {
		learnedPath := filepath.Join(r.o.ReportDir, "images.learned.txt")
		if err := os.WriteFile(learnedPath, rep.LearnedFile(), 0o644); err != nil {
			return nil, err
		}
		paths = append(paths, learnedPath)
	}
	// The control run's findings are in the drill's own summary.
	if summary := os.Getenv("GITHUB_STEP_SUMMARY"); summary != "" && !r.o.online {
		f, err := os.OpenFile(summary, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			_, err = f.WriteString(md + "\n")
			// A failed close can mean a failed write; don't drop its error.
			if cerr := f.Close(); err == nil {
				err = cerr
			}
		}
		if err != nil {
			r.p.warnf("couldn't append to GITHUB_STEP_SUMMARY: %v", err)
		}
	}
	return paths, nil
}

// teardown removes everything the run created, unless --keep.
func (r *run) teardown() {
	if r.docker == nil {
		return
	}
	if r.o.Keep && r.cluster != nil {
		r.p.kept(r.name, r.cluster.KubeconfigPath)
		return
	}
	if r.cluster != nil {
		if err := r.cluster.Delete(); err != nil {
			r.p.warnf("delete cluster %s: %v (run `gapdrill cleanup`)", r.name, err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if r.name != "" {
		_, _ = r.docker.Run(ctx, "rm", "--force", r.name+"-registry")
	}
	if r.networkUp {
		if _, err := r.docker.Run(ctx, "network", "rm", r.name); err != nil {
			r.p.warnf("remove network %s: %v (run `gapdrill cleanup`)", r.name, err)
		}
	}
	if r.tmpDir != "" {
		_ = os.RemoveAll(r.tmpDir)
	}
}

func randomID() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// uuidV4 returns a random RFC 9562 version 4 UUID.
func uuidV4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
