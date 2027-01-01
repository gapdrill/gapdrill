// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package allowlist

import (
	"encoding/json"
	"strings"
	"testing"
)

func found() *Report {
	return &Report{Drill: "web", MaxDrills: 25, AlwaysAllowed: []string{"10.20.0.0/16"}, Result: Result{
		Found: true, Minimal: true, Passing: 2,
		AllowList: []Entry{
			{Host: "cdn.example", Without: 4, Failed: []Failure{{Operation: "install", Why: "pull | failed"}}},
			{Host: "mirror.example", Without: 3, Failed: []Failure{{Operation: "install"}, {Operation: "cronjobs/report", Why: "exit 1"}}},
		},
		Unallowable: []Unallowable{{Host: "metadata", Why: "a host name needs a domain, such as pypi.org"}},
		Steps: []Step{
			{Number: 1, Phase: Grow, Allowed: []string{}, Failed: []Failure{{Operation: "install"}}},
			{Number: 2, Phase: Grow, Allowed: []string{"cdn.example", "mirror.example"}, Passed: true},
			{Number: 3, Phase: Shrink, Allowed: []string{"cdn.example"}, Failed: []Failure{{Operation: "install"}, {Operation: "cronjobs/report", Why: "exit 1"}}},
			{Number: 4, Phase: Shrink, Allowed: []string{"mirror.example"}, Failed: []Failure{{Operation: "install", Why: "pull | failed"}}},
		},
	}}
}

func TestMarkdown(t *testing.T) {
	want := "# Allow-list search: web\n\n" +
		"**Found a minimal allow-list: 2 hosts.** Drill 2 passed with them allowed, and without any one of them a drill failed. The search ran 4 drills.\n\n" +
		"| Host | Why it's needed |\n|---|---|\n" +
		"| `cdn.example` | Without it, drill 4 failed: install (pull \\| failed) |\n" +
		"| `mirror.example` | Without it, drill 3 failed: install, cronjobs/report (exit 1) |\n\n" +
		"Every drill also allowed the entries given with `--allow-host`, which the search doesn't shrink: `10.20.0.0/16`.\n\n" +
		"## Hosts the search couldn't allow\n\nThe release looked these up, but a drill can't let them through by name.\n\n" +
		"| Host | Why |\n|---|---|\n| `metadata` | A host name needs a domain, such as pypi.org |\n\n" +
		"## Drills\n\nThe search grows the allow-list from the hosts the failing operations looked up until a drill passes, then shrinks it with QuickXplain until every host left is needed.\n\n" +
		"| Drill | Phase | Allowed | Result |\n|---|---|---|---|\n" +
		"| 1 | grow | nothing | failed: install |\n" +
		"| 2 | grow | `cdn.example`, `mirror.example` | passed |\n" +
		"| 3 | shrink | `cdn.example` | failed: install, cronjobs/report (exit 1) |\n" +
		"| 4 | shrink | `mirror.example` | failed: install (pull \\| failed) |\n\n" +
		"Each drill's report and log are in `steps/NN/`.\n"
	if got := found().Markdown(); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestOutcome(t *testing.T) {
	one := found()
	one.AllowList = one.AllowList[:1]
	budget := found()
	budget.Minimal, budget.Reason = false, "The drill budget ran out after 25 drills, so the allow-list passes but may not be minimal."
	empty := &Report{Result: Result{Found: true, Minimal: true, Passing: 1, Steps: []Step{{Number: 1, Phase: Grow, Allowed: []string{}, Passed: true}}}}
	emptyGiven := &Report{AlwaysAllowed: []string{"pypi.org"}, Result: Result{Found: true, Minimal: true, Passing: 1}}
	for _, tt := range []struct {
		r    *Report
		want string
	}{
		{one, "**Found a minimal allow-list: 1 host.** Drill 2 passed with it allowed, and the drill without it failed. The search ran 4 drills."},
		{budget, "**Found an allow-list of 2 hosts** that passes (drill 2). The drill budget ran out after 25 drills, so the allow-list passes but may not be minimal. Run again with a larger `--max-drills` to shrink it."},
		{empty, "**The release needs no allow-list:** drill 1 passed with nothing allowed."},
		{emptyGiven, "**The release needs nothing more allowed:** drill 1 passed with only the entries given with `--allow-host`."},
		{&Report{Result: Result{Reason: "The drill fails anyway."}}, "**No allow-list found.** The drill fails anyway."},
		{&Report{Error: "drill 2 couldn't run: disk full.", Result: Result{Steps: []Step{{}}}}, "**The search stopped** after 1 drill: drill 2 couldn't run: disk full."},
	} {
		if got := tt.r.outcome(); got != tt.want {
			t.Errorf("got  %s\nwant %s", got, tt.want)
		}
	}
	// A report without a drill or hosts has no table of them.
	if got := empty.Markdown(); got != "# Allow-list search\n\n**The release needs no allow-list:** drill 1 passed with nothing allowed.\n\n## Drills\n\nThe search grows the allow-list from the hosts the failing operations looked up until a drill passes, then shrinks it with QuickXplain until every host left is needed.\n\n| Drill | Phase | Allowed | Result |\n|---|---|---|---|\n| 1 | grow | nothing | passed |\n\nEach drill's report and log are in `steps/NN/`.\n" {
		t.Errorf("got:\n%s", got)
	}
	if got := (&Report{Result: Result{Reason: "x"}}).Markdown(); got != "# Allow-list search\n\n**No allow-list found.** x\n" {
		t.Errorf("got:\n%q", got)
	}
}

func TestText(t *testing.T) {
	want := "# A minimal allow-list gapdrill found for web.\n" +
		"# Drill with it: gapdrill run --allow-host @out/allow-list.txt\n" +
		"10.20.0.0/16    # given with --allow-host\n" +
		"cdn.example     # without it, drill 4 failed: install (pull | failed)\n" +
		"mirror.example  # without it, drill 3 failed: install, cronjobs/report (exit 1)\n"
	if got := found().Text("out/allow-list.txt"); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	r := &Report{AlwaysAllowed: []string{"files.pythonhosted.org:443"}, Result: Result{Found: true, AllowList: []Entry{{Host: "a.example", Without: 2, Failed: []Failure{{Operation: "install", Why: "line one\nline two"}}}, {Host: "bb.example"}}}}
	want = "# An allow-list gapdrill found (the drill budget ran out, so it may not be minimal).\n" +
		"# Drill with it: gapdrill run --allow-host @allow-list.txt\n" +
		"files.pythonhosted.org:443  # given with --allow-host\n" +
		"a.example                   # without it, drill 2 failed: install (line one line two)\n" +
		"bb.example                  # not tried without: the drill budget ran out\n"
	if got := r.Text("allow-list.txt"); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestJSON(t *testing.T) {
	js, err := found().JSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(js), "}\n") || !strings.Contains(string(js), "\n  \"drill\": \"web\",\n  \"maxDrills\": 25,\n  \"alwaysAllowed\": [") {
		t.Errorf("%s", js)
	}
	var back Report
	if err := json.Unmarshal(js, &back); err != nil || back.Passing != 2 || len(back.AllowList) != 2 || back.AllowList[1].Without != 3 || len(back.Steps) != 4 || back.Steps[0].Allowed == nil {
		t.Errorf("%+v, %v", back, err)
	}
}

func TestMarkdownUnused(t *testing.T) {
	r := found()
	r.Unused = []string{"fallback.example"}
	if md := r.Markdown(); !strings.Contains(md, "\n\nNothing looked up `fallback.example` in the first drill that passed, so the search left it out without a drill.\n\nEvery drill also allowed") {
		t.Errorf("got:\n%s", md)
	}
	r.Unused = []string{"a.example", "b.example"}
	if md := r.Markdown(); !strings.Contains(md, "Nothing looked up `a.example`, `b.example` in the first drill that passed, so the search left them out without a drill.") {
		t.Errorf("got:\n%s", md)
	}
}
