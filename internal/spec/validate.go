// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package spec

import (
	"errors"
	"fmt"
	"strings"
)

// ValidateArchiveDigest checks the SHA-256 notation used for a shipped archive.
func ValidateArchiveDigest(value string) error {
	if !archiveSHA256.MatchString(value) {
		return errors.New("expected sha256: followed by 64 lowercase hex digits")
	}
	return nil
}

// ExpectedArchiveDigest reconciles a drill's pin with an optional CI pin.
func (b Bundle) ExpectedArchiveDigest(supplied string) (string, error) {
	if supplied == "" {
		supplied = b.ArchiveDigest
	}
	if supplied == "" {
		return "", nil
	}
	if b.OCIArchive == "" && b.ZarfPackage == "" {
		return "", errors.New("requires bundle.ociArchive or bundle.zarfPackage")
	}
	if err := ValidateArchiveDigest(supplied); err != nil {
		return "", err
	}
	if b.ArchiveDigest != "" && b.ArchiveDigest != supplied {
		return "", fmt.Errorf("drill requires %s, supplied %s", b.ArchiveDigest, supplied)
	}
	return supplied, nil
}

// Validate reports every problem in the drill at once, each prefixed with the
// field it belongs to.
func (d *Drill) Validate() error {
	var errs []error
	add := func(field, format string, args ...any) {
		errs = append(errs, fmt.Errorf("%s: %s", field, fmt.Sprintf(format, args...)))
	}

	if d.APIVersion != APIVersion {
		add("apiVersion", "must be %q, got %q", APIVersion, d.APIVersion)
	}
	if d.Kind != Kind {
		add("kind", "must be %q, got %q", Kind, d.Kind)
	}
	if !isDNSLabel(d.Metadata.Name) {
		add("metadata.name", "must be a lowercase DNS label (a-z, 0-9 and '-', at most 63 characters), got %q", d.Metadata.Name)
	}
	hasList := d.Bundle.ImagesFile != "" || len(d.Bundle.Images) != 0
	sources := 0
	for _, set := range []bool{hasList, d.Bundle.OCIArchive != "", d.Bundle.ZarfPackage != ""} {
		if set {
			sources++
		}
	}
	switch {
	case sources == 0:
		add("bundle", "set imagesFile, images, ociArchive or zarfPackage")
	case sources > 1:
		add("bundle", "set only one image source: ociArchive, zarfPackage, or imagesFile and images")
	}
	if _, err := d.Bundle.ExpectedArchiveDigest(""); err != nil {
		add("bundle.archiveDigest", "%v", err)
	}
	if d.Release.Chart == "" {
		add("release.chart", "is required")
	}
	if !isDNSLabel(d.Release.Name) || len(d.Release.Name) > 53 {
		add("release.name", "must be a lowercase DNS label of at most 53 characters, got %q", d.Release.Name)
	}
	if !isDNSLabel(d.Release.Namespace) {
		add("release.namespace", "must be a lowercase DNS label, got %q", d.Release.Namespace)
	}

	if len(d.Operations) == 0 {
		add("operations", "at least one operation is required")
	}
	seen := make(map[string]bool, len(d.Operations))
	installed := false
	for i, op := range d.Operations {
		f := fmt.Sprintf("operations[%d]", i)
		switch {
		case op.Name == "":
			add(f+".name", "is required")
		case seen[op.Name]:
			add(f+".name", "%q is used by an earlier operation", op.Name)
		}
		seen[op.Name] = true

		const choices = "helmInstall, helmUpgrade, helmRollback, helmTest, runCronJob, runCronJobs or exec"
		switch op.typeCount() {
		case 0:
			add(f, "set one of "+choices)
			continue
		case 1:
		default:
			add(f, "set only one of "+choices)
			continue
		}

		if !installed && (op.HelmUpgrade != nil || op.HelmRollback != nil || op.HelmTest != nil) {
			add(f+"."+op.Type(), "needs a helmInstall operation before it")
		}
		switch {
		case op.HelmInstall != nil:
			installed = true
		case op.HelmUpgrade != nil:
			if strings.TrimSpace(op.HelmUpgrade.Chart) == "" {
				add(f+".helmUpgrade.chart", "is required")
			}
		case op.HelmRollback != nil:
			if op.HelmRollback.Revision < 1 {
				add(f+".helmRollback.revision", "must be a positive Helm revision number")
			}
		case op.RunCronJob != nil:
			if !isDNSSubdomain(op.RunCronJob.Name) {
				add(f+".runCronJob.name", "must be a CronJob name, got %q", op.RunCronJob.Name)
			}
			if !isDNSLabel(op.RunCronJob.Namespace) {
				add(f+".runCronJob.namespace", "must be a lowercase DNS label, got %q", op.RunCronJob.Namespace)
			}
		case op.Exec != nil:
			if len(op.Exec.Command) == 0 || op.Exec.Command[0] == "" {
				add(f+".exec.command", "is required")
			}
		}
	}
	return errors.Join(errs...)
}
