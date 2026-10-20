// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/upstream"
)

// maxBody is GitHub's limit on the length of an issue body, in characters.
const maxBody = 65536

// entry is one release reported, with what it is compared with.
type entry struct {
	set      releaseSet
	prevName string // the earlier release's tag, or the pin's short commit
	prevRef  string // what GitHub's compare page names it by
	behind   int    // how many toolkit-lib releases the pin is behind, counting this one
	changes  *changes
}

// title returns the issue's title, which deduplication matches by its version (L.7-D2).
func (e *entry) title() string {
	t := "Upstream toolkit-lib " + e.set.version
	var extra []string
	if e.set.cli != "" {
		extra = append(extra, "CLI "+e.set.cli)
	}
	if e.set.schema != "" {
		extra = append(extra, "schema package "+e.set.schema)
	}
	if extra != nil {
		t += " (" + strings.Join(extra, ", ") + ")"
	}
	return t
}

// body renders the issue's Markdown body, kept under GitHub's limit by leaving out the longest diffs first.
func (e *entry) body(repo string) string {
	omitted := map[string]bool{}
	byLength := slices.SortedFunc(maps.Keys(e.changes.Diffs), func(a, b string) int {
		return len(e.changes.Diffs[b]) - len(e.changes.Diffs[a])
	})
	for {
		b := e.render(repo, omitted)
		if len(b) <= maxBody || len(omitted) == len(byLength) {
			if len(b) > maxBody {
				b = b[:maxBody-100] + "\n\n_The body was cut to fit GitHub's limit; see the compare page above._\n"
			}
			return b
		}
		omitted[byLength[len(omitted)]] = true
	}
}

func (e *entry) render(repo string, omitted map[string]bool) string {
	c := e.changes
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	compareURL := func(from, to string) string {
		return "https://github.com/" + upstream.Repository + "/compare/" + from + "..." + to
	}

	p("[`%s`](%s), compared with %s ([changes](%s)).", e.set.Tag, e.set.HTMLURL, e.prevName, compareURL(e.prevRef, e.set.Tag))
	p("The pin, [`%s`](https://github.com/%s/tree/%s) (toolkit-lib %s), is %s behind; [every change since the pin](%s).", upstream.Commit[:12], upstream.Repository, upstream.Commit, upstream.ToolkitLibVersion, plural(e.behind, "release"), compareURL(upstream.Commit[:12], e.set.Tag))
	if e.set.cli != "" {
		p("The CLI in this release is %s; `mise.toml` and `upstream.CLIVersion` pin %s.", e.set.cli, upstream.CLIVersion)
	}
	p("")
	if !c.watched() {
		p("**Nothing in the watched areas changed**, so this issue is opened closed; %s changed elsewhere.", plural(c.Unwatched, "file"))
	} else {
		names := slices.SortedFunc(maps.Keys(c.Areas), func(x, y string) int { return areaOrder(x) - areaOrder(y) })
		if c.Deps != nil {
			names = append(names, "dependencies")
		}
		p("**Watched areas that changed:** %s; %s changed elsewhere.", strings.Join(names, ", "), plural(c.Unwatched, "file"))
	}

	if _, ok := c.Areas[areaRegistry]; ok {
		p("")
		p("## Message registry")
		p("")
		r := c.Registry
		switch {
		case r.Err != "":
			p("The registry no longer parses, so the message codes can't be regenerated until `cmd/walle/internal/codes` learns its new shape: %s.", r.Err)
		case r.Added == nil && r.Removed == nil && r.Changed == nil:
			p("`messages.ts` changed, but no code's entry did.")
		}
		for _, x := range r.Added {
			p("- Added `%s` (%s%s): %s", x.Code, x.Maker, payloadSuffix(x.Payload), x.Description)
		}
		for _, x := range r.Removed {
			p("- Removed `%s` (%s%s): %s", x.Code, x.Maker, payloadSuffix(x.Payload), x.Description)
		}
		for _, ch := range r.Changed {
			p("- Changed `%s`: %s", ch.Code, strings.Join(ch.Fields, "; "))
		}
	}

	if files, ok := c.Areas[areaSchema]; ok {
		p("")
		p("## Cloud assembly schema")
		p("")
		p("%s.", change("Revision", c.Revision))
		p("")
		writeFiles(&b, files, schemaDir)
	}

	if files, ok := c.Areas[areaBootstrap]; ok {
		p("")
		p("## Bootstrap template")
		p("")
		p("%s.", change("Version", c.Bootstrap))
		writeDiffs(&b, files, c.Diffs, omitted)
	}

	var api []string
	for a := range c.Areas {
		if strings.HasPrefix(a, "toolkit-lib ") || slices.Contains(portedPackages, a) {
			api = append(api, a)
		}
	}
	if api != nil {
		p("")
		p("## Public API and engine")
		slices.SortFunc(api, func(x, y string) int { return areaOrder(x) - areaOrder(y) })
		for _, a := range api {
			p("")
			p("### %s", a)
			p("")
			writeFiles(&b, c.Areas[a], "")
			writeDiffs(&b, c.Areas[a], c.Diffs, omitted)
		}
	}

	if files, ok := c.Areas[areaFixtures]; ok {
		p("")
		p("## Fixtures")
		p("")
		p("`./walle upstream fixtures` would change %s of the corpus:", plural(len(files), "file"))
		p("")
		writeFiles(&b, files, "")
	}

	if c.Deps != nil {
		p("")
		p("## Dependencies")
		p("")
		p("| Package | Before | After |")
		p("| --- | --- | --- |")
		for _, d := range c.Deps {
			p("| `%s` | %s | %s |", d.Name, versions(d.Before), versions(d.After))
		}
	}

	if files, ok := c.Areas[areaLicensing]; ok {
		p("")
		p("## Licensing")
		p("")
		writeFiles(&b, files, "")
	}

	p("")
	p("## Changelog")
	p("")
	if log := strings.TrimSpace(e.set.Body); log != "" {
		for line := range strings.SplitSeq(log, "\n") {
			p("> %s", line)
		}
	} else {
		p("The release has no changelog.")
	}

	p("")
	p("---")
	p("")
	p("This report never moves the pin; moving it is a deliberate pull request, as [Moving the baseline](https://github.com/%s/blob/main/docs/getting-started/upstream-baseline.md#moving-the-baseline) describes.", repo)
	p("Opened by `./walle upstream report`; close this issue once its changes are carried over or decided against.")
	return b.String()
}

func writeFiles(b *strings.Builder, files []fileChange, trim string) {
	for _, f := range files {
		fmt.Fprintf(b, "- `%s` (%s)\n", strings.TrimPrefix(f.Path, trim), f.Kind)
	}
}

func writeDiffs(b *strings.Builder, files []fileChange, diffs map[string]string, omitted map[string]bool) {
	for _, f := range files {
		d, ok := diffs[f.Path]
		if !ok {
			continue
		}
		fmt.Fprintf(b, "\n<details><summary>Diff of <code>%s</code></summary>\n\n", f.Path)
		if omitted[f.Path] {
			fmt.Fprintf(b, "Left out to fit GitHub's limit on an issue body; see the changes on the compare page.\n")
		} else {
			fence := "```"
			for strings.Contains(d, fence) {
				fence += "`"
			}
			fmt.Fprintf(b, "%sdiff\n%s%s\n", fence, d, fence)
		}
		fmt.Fprintf(b, "\n</details>\n")
	}
}

func change(what string, v [2]string) string {
	switch {
	case v[0] == v[1]:
		return what + " " + orUnknown(v[1]) + ", unchanged"
	default:
		return what + " " + orUnknown(v[0]) + " → " + orUnknown(v[1])
	}
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func payloadSuffix(p string) string {
	if p == "" {
		return ""
	}
	return ", `" + p + "`"
}

func versions(vs []string) string {
	if vs == nil {
		return "none"
	}
	return strings.Join(vs, ", ")
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
