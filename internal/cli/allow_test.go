// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gapdrill/gapdrill/internal/allowlist"
)

func TestAllowList(t *testing.T) {
	got, err := allowList([]string{"PyPI.org:443, 10.20.0.0/16", "pypi.org:443", "[2001:db8::1]:53,2001:db8::/32", "files.pythonhosted.org."})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"pypi.org:443", "10.20.0.0/16", "[2001:db8::1]:53", "2001:db8::/32", "files.pythonhosted.org"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got, err := allowList(nil); err != nil || got != nil {
		t.Errorf("no flag: %v, %v", got, err)
	}
}

func TestAllowListFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "allow-list.txt")
	writeFile(t, path, "# the site's allow-list\n\nPyPI.org:443   # the index\n10.20.0.0/16, files.pythonhosted.org\r\n  pypi.org:443\n")
	got, err := allowList([]string{"example.com", "@" + path, "pypi.org:443"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"example.com", "pypi.org:443", "10.20.0.0/16", "files.pythonhosted.org"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	writeFile(t, path, "pypi.org\n\nlocalhost # no domain\n")
	if _, err := allowList([]string{"@" + path}); err == nil || !strings.HasPrefix(err.Error(), "--allow-host @"+path+", line 3: allow-list entry \"localhost\": ") {
		t.Errorf("got %v", err)
	}
}

// The allow-list a search writes is one --allow-host @FILE reads back.
func TestAllowListFileFromSearch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allow-list.txt")
	rep := &allowlist.Report{Drill: "web", AlwaysAllowed: []string{"10.20.0.0/16", "[2001:db8::1]:53"}, Result: allowlist.Result{
		Found: true, Minimal: true,
		AllowList: []allowlist.Entry{{Host: "cdn.example", Without: 4, Failed: []allowlist.Failure{{Operation: "install", Why: "pull # 2 failed"}}}, {Host: "mirror.example"}},
	}}
	if err := os.WriteFile(path, []byte(rep.Text(path)), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := allowList([]string{"@" + path})
	if want := []string{"10.20.0.0/16", "[2001:db8::1]:53", "cdn.example", "mirror.example"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, %v; want %v", got, err, want)
	}
}
