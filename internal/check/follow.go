// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package check

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// maxFollowDepth bounds how deep releases that deploy releases are
// followed: an umbrella chart's releases and theirs, and theirs.
const maxFollowDepth = 3

// commandTimeout bounds each helm and git command a follower runs, so a
// registry or git server that stops answering fails its release rather than
// the check.
var commandTimeout = 10 * time.Minute

// gitProtocols are the transports git may use to fetch a followed chart,
// as GIT_ALLOW_PROTOCOL gives them: never ext:: or file://.
var gitProtocols = "https:http:ssh:git"

// scpURL is git's user@host:path form of an SSH URL.
var scpURL = regexp.MustCompile(`^[A-Za-z0-9._-]+@[A-Za-z0-9.-]+:[^/-]`)

// errNotHelm is a git source that isn't a Helm chart.
var errNotHelm = errors.New("not a Helm chart")

// follower fetches and renders the charts of the releases rendered charts
// deploy through Flux and Argo CD. It's safe for concurrent use: each chart
// is fetched once, and each release renders once for the same values.
type follower struct {
	ctx context.Context
	in  Input
	dir string
	sem chan struct{} // bounds the helm and git processes
	mu  sync.Mutex
	// fetched caches charts, and git checkouts, by source; renders caches
	// renders by chart, release and values; built caches dependency builds
	// by chart directory.
	fetched map[string]*fetch
	renders map[string]*followedRender
	built   map[string]*build
}

type fetch struct {
	once sync.Once
	dest string // where it's fetched to
	path string // the chart directory, or for git the checkout
	err  error
}

type build struct {
	once sync.Once
	err  error
}

type followedRender struct {
	once      sync.Once
	manifests string
	err       error
}

func newFollower(ctx context.Context, in Input, dir string) *follower {
	return &follower{
		ctx: ctx, in: in, dir: dir,
		sem:     make(chan struct{}, min(runtime.GOMAXPROCS(0), 8)),
		fetched: map[string]*fetch{},
		renders: map[string]*followedRender{},
		built:   map[string]*build{},
	}
}

// follow renders the releases the manifests deploy, and the ones those
// deploy, and returns their workloads, each named for the object that
// deploys it, and the releases. ns is the manifests' namespace; chain holds
// the releases being followed, to stop a release that deploys itself.
func (f *follower) follow(manifests, ns string, depth int, chain []string) ([]Workload, []Release) {
	deps, err := gitopsReleases(manifests, ns)
	if err != nil {
		return nil, nil // the manifests were read once already
	}
	type result struct {
		ws []Workload
		rs []Release
	}
	results := make([]result, len(deps))
	var wg sync.WaitGroup
	for i, d := range deps {
		wg.Go(func() { results[i].ws, results[i].rs = f.one(d, depth, chain) })
	}
	wg.Wait()
	var ws []Workload
	var rs []Release
	for _, r := range results {
		ws = append(ws, r.ws...)
		rs = append(rs, r.rs...)
	}
	return ws, rs
}

func (f *follower) one(d deployment, depth int, chain []string) ([]Workload, []Release) {
	rel := Release{Owner: d.owner, Release: d.release, Namespace: d.namespace, Note: d.note}
	if d.source.kind != "" {
		rel.Source = d.source.String()
	}
	key := d.source.key() + "\x00" + d.namespace + "/" + d.release
	switch {
	case d.skip != "":
		rel.Skipped = d.skip
	case d.err != nil:
		rel.Error = d.err.Error()
	case depth >= maxFollowDepth:
		rel.Skipped = fmt.Sprintf("releases nested more than %d deep aren't followed", maxFollowDepth)
	case slices.Contains(chain, key):
		rel.Skipped = "it deploys the release that deploys it"
	}
	if rel.Skipped != "" || rel.Error != "" {
		return nil, []Release{rel}
	}
	manifests, err := f.render(d)
	if errors.Is(err, errNotHelm) {
		rel.Skipped = "its source isn't a Helm chart: it has no Chart.yaml"
		return nil, []Release{rel}
	}
	if err != nil {
		rel.Error = err.Error()
		return nil, []Release{rel}
	}
	ws, err := RenderedWorkloads(manifests)
	if err != nil {
		rel.Error = err.Error()
		return nil, []Release{rel}
	}
	applyImages(ws, d.images)
	for i := range ws {
		ws[i].Name += " (" + d.owner + ")"
	}
	rel.Workloads = len(ws)
	nested, releases := f.follow(manifests, d.namespace, depth+1, append(slices.Clone(chain), key))
	return append(ws, nested...), append([]Release{rel}, releases...)
}

// render renders a release's chart with its values, once for each chart,
// release and values.
func (f *follower) render(d deployment) (string, error) {
	values, err := json.Marshal(d.values) // map keys sort, so equal values give equal keys
	if err != nil {
		return "", fmt.Errorf("its values: %w", err)
	}
	set := make([]string, len(d.set))
	for i, s := range d.set {
		set[i] = s.flag + " " + s.value
	}
	key := strings.Join([]string{d.source.key(), d.release, d.namespace, string(values),
		strings.Join(set, "\x00"), strings.Join(d.valueFiles, "\x00"), fmt.Sprint(d.fromRoot)}, "\x01")
	f.mu.Lock()
	r, ok := f.renders[key]
	if !ok {
		r = &followedRender{}
		f.renders[key] = r
	}
	f.mu.Unlock()
	r.once.Do(func() { r.manifests, r.err = f.renderOnce(d, values) })
	return r.manifests, r.err
}

func (f *follower) renderOnce(d deployment, values []byte) (string, error) {
	root, chart, err := f.fetch(d.source)
	if err != nil {
		return "", err
	}
	args := []string{"template", d.release, chart, "--namespace", d.namespace}
	if f.in.KubeVersion != "" {
		args = append(args, "--kube-version", f.in.KubeVersion)
	}
	base := chart
	if d.fromRoot {
		base = root
	}
	for _, file := range d.valueFiles {
		p, err := within(base, file)
		if err != nil {
			return "", fmt.Errorf("its value file %s: %w", file, err)
		}
		args = append(args, "--values", p)
	}
	if len(d.values) > 0 {
		file, err := os.CreateTemp(f.dir, "values-*.json")
		if err != nil {
			return "", err
		}
		_, err = file.Write(values)
		if cerr := file.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return "", err
		}
		args = append(args, "--values", file.Name()) // JSON is YAML
	}
	for _, s := range d.set {
		args = append(args, s.flag, s.value)
	}
	out, err := f.run(f.in.HelmBin, nil, args...)
	// A chart in git may leave its dependencies for helm to fetch.
	if err != nil && root != "" && strings.Contains(err.Error(), "missing in charts/ directory") {
		f.mu.Lock()
		b, ok := f.built[chart]
		if !ok {
			b = &build{}
			f.built[chart] = b
		}
		f.mu.Unlock()
		b.once.Do(func() { _, b.err = f.run(f.in.HelmBin, nil, "dependency", "build", chart) })
		if b.err != nil {
			return "", b.err
		}
		out, err = f.run(f.in.HelmBin, nil, args...)
	}
	return out, err
}

// fetch fetches a chart once, and a git repository's revision once for
// every chart in it. It returns the git checkout, for a git source, and the
// chart's directory.
func (f *follower) fetch(s chartSource) (root, chart string, err error) {
	for _, v := range []string{s.url, s.chart, s.version} {
		if strings.HasPrefix(v, "-") {
			return "", "", fmt.Errorf("its source names %q, which isn't a chart or revision", v)
		}
	}
	key := s.key()
	if s.kind == "git" {
		key = chartSource{kind: s.kind, url: s.url, version: s.version}.key()
	}
	f.mu.Lock()
	c, ok := f.fetched[key]
	if !ok {
		c = &fetch{dest: filepath.Join(f.dir, fmt.Sprintf("chart-%d", len(f.fetched)))}
		f.fetched[key] = c
	}
	f.mu.Unlock()
	c.once.Do(func() { c.path, c.err = f.fetchOnce(s, c.dest) })
	if c.err != nil || s.kind != "git" {
		return "", c.path, c.err
	}
	if chart, err = within(c.path, s.chart); err != nil {
		return "", "", fmt.Errorf("its chart path %s: %w", s.chart, err)
	}
	if _, err := os.Stat(filepath.Join(chart, "Chart.yaml")); err != nil {
		return "", "", errNotHelm
	}
	return c.path, chart, nil
}

func (f *follower) fetchOnce(s chartSource, dest string) (string, error) {
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return "", err
	}
	if s.kind == "git" {
		return dest, f.clone(s.url, s.version, dest)
	}
	args := []string{"pull", s.url}
	if s.kind == "helm" {
		args = []string{"pull", s.chart, "--repo", s.url}
	}
	if s.version != "" {
		args = append(args, "--version", s.version)
	}
	args = append(args, "--untar", "--untardir", dest, "--destination", dest)
	if _, err := f.run(f.in.HelmBin, nil, args...); err != nil {
		return "", err
	}
	dirs, err := os.ReadDir(dest)
	if err != nil {
		return "", err
	}
	var charts []string
	for _, e := range dirs {
		if _, err := os.Stat(filepath.Join(dest, e.Name(), "Chart.yaml")); err == nil {
			charts = append(charts, filepath.Join(dest, e.Name()))
		}
	}
	if len(charts) != 1 {
		return "", fmt.Errorf("helm pull unpacked %d charts", len(charts))
	}
	return charts[0], nil
}

// clone checks out a revision of a git repository, shallowly: fetching the
// revision by name works for a branch, a tag, a ref or a commit.
func (f *follower) clone(url, rev, dest string) error {
	if !gitURLAllowed(url) {
		return fmt.Errorf("git URL %q isn't https, http, ssh or git", url)
	}
	if rev == "" {
		rev = "HEAD"
	}
	env := []string{"GIT_ALLOW_PROTOCOL=" + gitProtocols, "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1"}
	if os.Getenv("GIT_SSH_COMMAND") == "" {
		env = append(env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	}
	for _, args := range [][]string{
		{"init", "--quiet", dest},
		// A transfer slower than 1 kB/s for a minute is a stalled server.
		{"-C", dest, "-c", "http.lowSpeedLimit=1000", "-c", "http.lowSpeedTime=60", "fetch", "--quiet", "--depth", "1", "--", url, rev},
		{"-C", dest, "-c", "advice.detachedHead=false", "checkout", "--quiet", "FETCH_HEAD"},
	} {
		if _, err := f.run("git", env, args...); err != nil {
			return err
		}
	}
	return nil
}

func gitURLAllowed(url string) bool {
	if scheme, _, ok := strings.Cut(url, "://"); ok {
		return slices.Contains(strings.Split(gitProtocols, ":"), scheme)
	}
	return scpURL.MatchString(url)
}

// within joins a relative path to base and makes sure it stays inside.
func within(base, rel string) (string, error) {
	p := filepath.Clean(filepath.FromSlash(strings.TrimPrefix(rel, "/")))
	if !filepath.IsLocal(p) {
		return "", errors.New("it leaves its repository")
	}
	return filepath.Join(base, p), nil
}

// run runs a helm or git command, a few at a time, and returns its output.
func (f *follower) run(bin string, env []string, args ...string) (string, error) {
	select {
	case f.sem <- struct{}{}:
	case <-f.ctx.Done():
		return "", f.ctx.Err()
	}
	defer func() { <-f.sem }()
	ctx, cancel := context.WithTimeout(f.ctx, commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = f.dir
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	// Stop the programs the command starts too, such as git's HTTP helper.
	killGroup(cmd)
	cmd.WaitDelay = 10 * time.Second
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			msg = fmt.Sprintf("timed out after %s", commandTimeout)
		case msg == "":
			msg = err.Error()
		}
		name := filepath.Base(bin)
		if name != "git" {
			name = "helm"
			// Helm prints its warnings before the error.
			if i := strings.Index(msg, "\nError: "); i >= 0 {
				msg = msg[i+1:]
			}
		}
		return "", fmt.Errorf("%s %s: %s", name, subcommand(args), msg)
	}
	return string(out), nil
}

// subcommand is a git or helm command's subcommand, after git's -C and -c
// options.
func subcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-C" || args[i] == "-c" {
			i++
			continue
		}
		return args[i]
	}
	return ""
}

// mergeReleases adds the releases a configuration followed to those found
// so far. The default configuration's are the releases the drill's values
// deploy, and one that doesn't render there is an error. A failure in
// another configuration is counted with the release instead, as a setting
// that doesn't render on its own is.
func mergeReleases(into map[string]Release, rs []Release, isDefault bool) {
	for _, r := range rs {
		k := r.Owner + "\x00" + r.Source + "\x00" + r.Namespace + "/" + r.Release
		old, ok := into[k]
		switch {
		case !ok && !isDefault:
			r.Optional = true
			if r.Error != "" {
				r.FailedConfigurations, r.ConfigurationError, r.Error = 1, r.Error, ""
			}
			into[k] = r
		case !ok:
			into[k] = r
		case r.Error != "" && isDefault:
			if old.Error == "" {
				old.Error = r.Error
			}
		case r.Error != "":
			old.FailedConfigurations++
			if old.ConfigurationError == "" {
				old.ConfigurationError = r.Error
			}
		default:
			old.Workloads = max(old.Workloads, r.Workloads)
		}
		if ok {
			into[k] = old
		}
	}
}

func sortedReleases(m map[string]Release) []Release {
	out := make([]Release, 0, len(m))
	for _, r := range m {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Owner != out[j].Owner {
			return out[i].Owner < out[j].Owner
		}
		return out[i].Source < out[j].Source
	})
	return out
}
