// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

// Package cli implements the gapdrill command line.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/gapdrill/gapdrill/internal/report"
	"github.com/gapdrill/gapdrill/internal/runner"
	"github.com/gapdrill/gapdrill/internal/spec"
	"github.com/gapdrill/gapdrill/internal/version"
)

// exitError carries a process exit code through cobra without printing
// anything more; the runner has already reported the outcome.
type exitError struct{ code int }

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

// Execute runs the command line and returns the process exit code.
func Execute(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	root := newRoot(stdout, stderr)
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)
	err := root.ExecuteContext(ctx)
	var ee exitError
	switch {
	case err == nil:
		return runner.ExitPassed
	case errors.As(err, &ee):
		return ee.code
	default:
		fmt.Fprintln(stderr, "gapdrill:", err)
		return runner.ExitUsage
	}
}

func newRoot(stdout, stderr io.Writer) *cobra.Command {
	root := &cobra.Command{
		Use:   "gapdrill",
		Short: "Test that a Helm release works without internet access",
		Long: `gapdrill runs a Helm release in a local kind cluster that has no internet
access and can pull images only from the release's offline bundle. It then runs
the operations users depend on and reports which ones fail, and why.`,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(newRun(stdout, stderr), newCheck(stdout), newInit(stdout), newCompare(stdout), newVerifyReport(stdout), newAttest(stdout), newValidate(stdout), newCleanup(stdout), newVersion(stdout))
	return root
}

// autoFlags describe a drill built from flags instead of a drill file, for
// `run --chart` and `init`.
type autoFlags struct {
	chart, name, namespace, imagesFile, ociArchive string
	zarfPackage, archiveDigest                     string
	images, values, set                            []string
}

// autoFlagNames are the flags that only mean something with --chart.
var autoFlagNames = []string{"images", "image", "oci-archive", "zarf-package", "name", "namespace", "values", "set"}

func (a *autoFlags) register(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&a.chart, "chart", "", "the chart to drill: a local chart directory or any reference Helm accepts")
	f.StringVar(&a.imagesFile, "images", "", "file listing the bundle's images, one per line")
	registerArchiveDigest(cmd, &a.archiveDigest)
	f.StringVar(&a.ociArchive, "oci-archive", "", "shipped OCI image-layout tar containing the release images")
	f.StringVar(&a.zarfPackage, "zarf-package", "", "shipped Zarf package (.tar.zst or .tar) whose images are the bundle")
	f.StringArrayVar(&a.images, "image", nil, "an image in the bundle (repeatable)")
	f.StringVar(&a.name, "name", "", "release name (default: the chart's name)")
	f.StringVar(&a.namespace, "namespace", "", "release namespace (default: the release name)")
	f.StringArrayVar(&a.values, "values", nil, "a values file (repeatable)")
	f.StringArrayVar(&a.set, "set", nil, "a chart value, as key=value (repeatable)")
}

// An explicitly empty flag (for example, an unset CI variable) is an error.
func registerArchiveDigest(cmd *cobra.Command, target *string) {
	cmd.Flags().Func("archive-digest", "expected `SHA256` of the entire OCI archive (sha256: followed by 64 hex digits)", func(value string) error {
		if value == "" {
			return errors.New("expected a nonempty OCI archive digest")
		}
		if err := spec.ValidateArchiveDigest(value); err != nil {
			return err
		}
		*target = value
		return nil
	})
}

// drill builds the drill the flags describe. Paths are relative to the
// current directory.
func (a *autoFlags) drill() (*spec.Drill, error) {
	if a.ociArchive == "" && a.zarfPackage == "" && a.imagesFile == "" && len(a.images) == 0 {
		return nil, errors.New("--chart needs the bundle's images: use --oci-archive TAR, --zarf-package FILE, or --images FILE or --image REF")
	}
	var set map[string]string
	for _, kv := range a.set {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("--set %q: want key=value", kv)
		}
		if set == nil {
			set = map[string]string{}
		}
		set[k] = v
	}
	dir, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	d, err := spec.Auto(spec.AutoOptions{
		Chart:         a.chart,
		Name:          a.name,
		Namespace:     a.namespace,
		ImagesFile:    a.imagesFile,
		OCIArchive:    a.ociArchive,
		ZarfPackage:   a.zarfPackage,
		ArchiveDigest: a.archiveDigest,
		Images:        a.images,
		ValuesFiles:   a.values,
		Set:           set,
		Dir:           dir,
	})
	if err != nil {
		return nil, fmt.Errorf("can't build a drill from the flags: %w", err)
	}
	return d, nil
}

func newRun(stdout, stderr io.Writer) *cobra.Command {
	o := runner.Options{Stdout: stdout, Stderr: stderr}
	var auto autoFlags
	var registryOverride string
	var allowHosts []string
	var findAllowList bool
	var maxDrills int
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run a drill",
		Long: `Run a drill: create an offline cluster, run the drill's operations and
write report.md and report.json.

The drill comes from a drill file (--file), or from flags when --chart is set:
install the chart, run every CronJob once, and run the chart's tests if it has
any.

With --control, a drill that fails runs again on a fresh cluster that can
reach the internet, after the first is gone. The report then says which
failed operations fail only offline, and which fail online too, so the
network isn't their cause. The exit code is the offline drill's.

With --registry-override, the drill installs the way a site that can't
configure registry mirrors does: the nodes get no mirrors, the bundle's
images are served only as registry.gapdrill.invalid/PATH, and the charts'
registry values point there: the named ones, or with auto the ones
gapdrill check --registry-override auto finds. A pod that pulls an image by
any other registry's name fails, and the report names the image and the
workload.

With --allow-host, the drill runs on a network like a site that lets a few
hosts through its firewall. Each allowed name resolves, to the addresses it
has as the drill begins, and only those addresses (and the port, if given)
are reachable. Every other name still gets NXDOMAIN and every other address
is still rejected. The report lists which workloads looked up each allowed
name, and which allowed names nothing used. --allow-host @FILE reads the
entries from a file, one or more per line.

With --find-allow-list, gapdrill runs drill after drill, each on a fresh
cluster, to find a minimal allow-list for the release: it allows the hosts
the failing operations looked up until a drill passes, then drops hosts
until, without any one that is left, a drill fails. --allow-host entries
are allowed in every drill and never dropped. It writes allow-list.txt, to
hand to the firewall team or drill with --allow-host @FILE, and
allow-list.md with the drill that failed without each host. --max-drills
bounds the search, and --timeout each drill.

Exit codes: 0 every operation passed; 1 an operation failed; 2 the drill
couldn't run (setup, isolation or verification failed); 3 invalid input.
With --find-allow-list: 0 an allow-list was found; 1 none makes the drill
pass; 2 a drill couldn't run; 3 invalid input.`,
		Example: `  gapdrill run                                          # reads ./gapdrill.yaml
  gapdrill run --chart ./charts/web --images images.txt
  gapdrill run --control                                # on failure, rerun online to find the cause
  gapdrill run --registry-override auto                 # no mirrors: every image must come from the site's registry
  gapdrill run --allow-host pypi.org:443,10.20.0.0/16   # a site that lets a few hosts through
  gapdrill run --find-allow-list                        # the fewest hosts the release needs let through`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if o.Control && o.Learn {
				return errors.New("--control and --learn can't be combined: a learn run already pulls images online")
			}
			var err error
			if cmd.Flags().Changed("registry-override") {
				if o.Learn {
					return errors.New("--registry-override and --learn can't be combined: a learn run pulls images by their own registries' names")
				}
				if o.RegistryOverride, err = registryValues(registryOverride); err != nil {
					return err
				}
			}
			if o.AllowHosts, err = allowList(allowHosts); err != nil {
				return err
			}
			if findAllowList {
				for _, name := range []string{"control", "learn", "keep"} {
					if cmd.Flags().Changed(name) {
						return fmt.Errorf("--find-allow-list and --%s can't be combined: the search runs many drills, each on its own cluster", name)
					}
				}
				if maxDrills < 1 {
					return errors.New("--max-drills must be at least 1")
				}
			} else if cmd.Flags().Changed("max-drills") {
				return errors.New("--max-drills needs --find-allow-list")
			}
			if auto.chart != "" {
				if cmd.Flags().Changed("file") {
					return errors.New("use --file or --chart, not both")
				}
				d, err := auto.drill()
				if err != nil {
					return err
				}
				o.Drill = d
			} else {
				for _, name := range autoFlagNames {
					if cmd.Flags().Changed(name) {
						return fmt.Errorf("--%s needs --chart", name)
					}
				}
			}
			o.ArchiveDigest = auto.archiveDigest
			run := runner.Run
			if findAllowList {
				run = func(ctx context.Context, o runner.Options) int { return runner.FindAllowList(ctx, o, maxDrills) }
			}
			if code := run(cmd.Context(), o); code != runner.ExitPassed {
				return exitError{code}
			}
			return nil
		},
	}
	auto.register(cmd)
	f := cmd.Flags()
	f.StringVarP(&o.DrillPath, "file", "f", "gapdrill.yaml", "drill file")
	f.StringVar(&o.ReportDir, "report-dir", "gapdrill-report", "directory for report.md and report.json")
	f.BoolVar(&o.Keep, "keep", false, "keep the cluster afterwards for debugging (remove it with `gapdrill cleanup`)")
	f.DurationVar(&o.Timeout, "timeout", 30*time.Minute, "limit for the whole drill")
	f.StringVar(&o.ProbeURL, "probe-url", runner.DefaultProbeURL, "URL that must be reachable before isolation and unreachable after")
	f.BoolVarP(&o.Verbose, "verbose", "v", false, "print details of each phase")
	f.BoolVar(&o.Learn, "learn", false, "let the nodes pull images the bundle lacks from their own registries (pods stay offline), and write every image the release pulled to images.learned.txt")
	f.BoolVar(&o.Control, "control", false, "if the drill fails, run it again online on a fresh cluster and report which failures happen only offline")
	f.StringArrayVar(&allowHosts, "allow-host", nil, "let the cluster reach a host, address or address range, optionally with :PORT, as a site's allow-list does (repeatable, comma-separated, or @FILE)")
	f.BoolVar(&findAllowList, "find-allow-list", false, "run drills to find a minimal allow-list for the release, and write it to allow-list.txt")
	f.IntVar(&maxDrills, "max-drills", 25, "with --find-allow-list, the most drills the search runs")
	f.StringVar(&registryOverride, "registry-override", "", "drill with no registry mirrors: serve the bundle only under a site registry's name and point the chart values that set the image registry (comma-separated, or auto) at it")
	return cmd
}

func newInit(stdout io.Writer) *cobra.Command {
	var a autoFlags
	var out string
	var force bool
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Write a drill file for a chart",
		Long: `Write a drill file that installs the chart, runs every CronJob once and runs
the chart's tests if it has any: the drill "gapdrill run --chart" runs. Edit it
to add the operations your users depend on.`,
		Example: `  gapdrill init --chart ./charts/web --images images.txt
  gapdrill run`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			if a.chart == "" {
				return errors.New("--chart is required")
			}
			d, err := a.drill()
			if err != nil {
				return err
			}
			abs, err := filepath.Abs(out)
			if err != nil {
				return err
			}
			b, err := spec.InitFile(d, filepath.Dir(abs))
			if err != nil {
				return err
			}
			flags := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
			if !force {
				flags |= os.O_EXCL
			}
			f, err := os.OpenFile(out, flags, 0o644)
			if errors.Is(err, fs.ErrExist) {
				return fmt.Errorf("%s already exists (use --force to overwrite it)", out)
			}
			if err != nil {
				return err
			}
			_, err = f.Write(b)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
			if _, err := spec.Load(out); err != nil {
				return fmt.Errorf("wrote %s, but it doesn't load (this is a gapdrill bug): %w", out, err)
			}
			next := "gapdrill run"
			if out != "gapdrill.yaml" {
				next += " -f " + out
			}
			fmt.Fprintf(stdout, "Wrote %s. Add the steps your users depend on, then run: %s\n", out, next)
			return nil
		},
	}
	a.register(cmd)
	cmd.Flags().StringVarP(&out, "output", "o", "gapdrill.yaml", "file to write")
	cmd.Flags().BoolVar(&force, "force", false, "overwrite the file if it exists")
	return cmd
}

func newCompare(stdout io.Writer) *cobra.Command {
	var checkOperations bool
	cmd := &cobra.Command{
		Use:   "compare BASE HEAD",
		Short: "List the findings that are new or fixed since another run",
		Long: `Compare the report.json files of two runs of a drill, and print the findings
that are new in HEAD or fixed since BASE, as Markdown for a pull request
comment. Findings match by their id, which depends on what they're about and
the workload behind them, not on pod names or times.

With --check-operations, also list operations that newly failed in HEAD.
Operations match by name and type, including when a failure has no findings.

Both reports must come from the same drill, matched by metadata.name.

Exit codes are 0 for no regressions under the selected checks, 1 for a
regression, 2 when a drill couldn't run and 3 for invalid input.`,
		Example: "  gapdrill compare main-report/report.json gapdrill-report/report.json",
		Args:    cobra.ExactArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			base, err := readReport(args[0])
			if err != nil {
				return err
			}
			head, err := readReport(args[1])
			if err != nil {
				return err
			}
			for i, r := range []*report.Report{base, head} {
				if r.Verdict == report.Errored {
					fmt.Fprintf(stdout, "The drill in %s couldn't run, so there's nothing to compare: %s\n", args[i], r.Error)
					return exitError{runner.ExitError}
				}
				if checkOperations {
					if err := r.CheckOperationIdentities(); err != nil {
						return fmt.Errorf("%s: %w", args[i], err)
					}
				}
			}
			// Findings of two different drills don't describe one change. CI
			// can fetch the wrong drill's report when two drills share an
			// artifact name.
			if base.Drill != head.Drill {
				return fmt.Errorf("%s is a report of drill %q and %s of drill %q; compare two runs of the same drill", args[0], base.Drill, args[1], head.Drill)
			}
			c := report.Compare(base, head, checkOperations)
			fmt.Fprint(stdout, c.Markdown(head.Drill))
			if len(c.New) > 0 || len(c.NewlyFailed) > 0 {
				return exitError{runner.ExitFailed}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&checkOperations, "check-operations", false, "also fail for newly failing operations, matched by name and type")
	return cmd
}

// readReport checks that the report describes a run before using it as
// evidence that findings appeared or disappeared.
func readReport(path string) (*report.Report, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return decodeReport(path, b)
}

// decodeReport checks a report.json already read from path.
func decodeReport(path string, b []byte) (*report.Report, error) {
	var r report.Report
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if r.SchemaVersion != report.SchemaVersion {
		return nil, fmt.Errorf("%s: unsupported report schema %q, want %q", path, r.SchemaVersion, report.SchemaVersion)
	}
	switch r.Verdict {
	case report.Errored:
		return &r, nil // setup can fail before the first operation
	case report.Passed, report.Failed:
	default:
		return nil, fmt.Errorf("%s: invalid report verdict %q, want passed, failed or error", path, r.Verdict)
	}
	if len(r.Operations) == 0 {
		return nil, fmt.Errorf("%s: a %s report must contain operations", path, r.Verdict)
	}
	for i, op := range r.Operations {
		switch op.Status {
		case report.StatusPassed, report.StatusFailed, report.StatusSkipped:
		default:
			return nil, fmt.Errorf("%s: invalid operations[%d].status %q", path, i, op.Status)
		}
	}
	if (r.FailedCount() > 0) != (r.Verdict == report.Failed) {
		return nil, fmt.Errorf("%s: verdict %q disagrees with the operation results", path, r.Verdict)
	}
	return &r, nil
}

func newValidate(stdout io.Writer) *cobra.Command {
	var path, archiveDigest string
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Check a drill file without running it",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			d, images, err := runner.Validate(cmd.Context(), path, archiveDigest)
			if err != nil {
				return err
			}
			fmt.Fprintf(stdout, "%s: drill %q is valid: %d operations, %d bundle images\n", path, d.Metadata.Name, len(d.Operations), len(images))
			return nil
		},
	}
	registerArchiveDigest(cmd, &archiveDigest)
	cmd.Flags().StringVarP(&path, "file", "f", "gapdrill.yaml", "drill file")
	return cmd
}

func newCleanup(stdout io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:   "cleanup",
		Short: "Remove clusters, registries and networks left by earlier runs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runner.Cleanup(cmd.Context(), stdout)
		},
	}
}

func newVersion(stdout io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the gapdrill version",
		Args:  cobra.NoArgs,
		Run: func(*cobra.Command, []string) {
			fmt.Fprintln(stdout, version.String())
		},
	}
}
