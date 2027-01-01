// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"reflect"
	"testing"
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
