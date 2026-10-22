// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/codes"
	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/upstream"
)

// The watched areas (L.7-D4), in the order the issue body shows them.
// A file of upstream is in at most one; a file in none is not watched.
const (
	areaRegistry  = "registry"
	areaSchema    = "schema"
	areaBootstrap = "bootstrap"
	areaFixtures  = "fixtures"
	areaLicensing = "licensing"
)

const (
	toolkitLib    = "packages/@aws-cdk/toolkit-lib/"
	schemaDir     = "packages/@aws-cdk/cloud-assembly-schema/schema/"
	versionFile   = schemaDir + "version.json"
	bootstrapFile = "packages/aws-cdk/lib/api/bootstrap/bootstrap-template.yaml"
	yarnLock      = "yarn.lock"
)

// portedPackages are the packages under packages/@aws-cdk whose lib/ the port draws on.
// toolkit-lib's is split further, by [toolkitAreas]; each other package's lib/ is one area, named by the package.
var portedPackages = []string{"toolkit-lib", "cloudformation-diff", "cdk-assets-lib", "cloud-assembly-api", "cloud-assembly-schema"}

// licensingFiles are the licence files of the packages the port draws on, and of the CLI (L.6's list).
var licensingFiles = func() []string {
	files := []string{"packages/aws-cdk/NOTICE", "packages/aws-cdk/THIRD_PARTY_LICENSES"}
	for _, p := range portedPackages {
		files = append(files, "packages/@aws-cdk/"+p+"/NOTICE", "packages/@aws-cdk/"+p+"/THIRD_PARTY_LICENSES")
	}
	return files
}()

// toolkitAreas are the export areas of toolkit-lib's lib/index.ts (lines 9-20), each a directory under lib/.
// diff marks the public areas whose unified diffs the body shows.
var toolkitAreas = []struct {
	dir  string
	diff bool
}{
	{"toolkit", true},
	{"actions", true},
	{"payloads", true},
	{"api/io", true},
	{"api/aws-auth", false},
	{"api/cloud-assembly", false},
	{"api/tags", false},
	{"api/plugin", false},
	{"api/source-tracing", false},
}

// watchedDeps are the packages whose versions yarn.lock resolves that the port copies from: the resource database `./walle upstream spec` reads (J.1), and mime's types (H.2).
// A change to yarn.lock is watched only when it changes one of these.
var watchedDeps = []string{"@aws-cdk/aws-service-spec", "mime"}

// classify returns the watched area a file of upstream, named by its path from the repository root, belongs to, or "" when it is in none.
// Tests are left out, other than the fixtures `./walle upstream fixtures` copies, and so are packages the port doesn't draw on.
func classify(name string) string {
	switch {
	case name == codes.UpstreamPath:
		return areaRegistry
	case upstream.InCorpus(name):
		return areaFixtures
	case strings.HasPrefix(name, schemaDir):
		return areaSchema
	case name == bootstrapFile:
		return areaBootstrap
	case slices.Contains(licensingFiles, name):
		return areaLicensing
	}
	if rel, ok := strings.CutPrefix(name, toolkitLib+"lib/"); ok {
		for _, a := range toolkitAreas {
			if strings.HasPrefix(rel, a.dir+"/") {
				return "toolkit-lib " + a.dir
			}
		}
		if rel == "index.ts" {
			return "toolkit-lib exports"
		}
		return "toolkit-lib engine"
	}
	for _, p := range portedPackages[1:] {
		if strings.HasPrefix(name, "packages/@aws-cdk/"+p+"/lib/") {
			return p
		}
	}
	return ""
}

// diffed reports whether the body shows a unified diff of a file in area.
func diffed(area string) bool {
	if area == areaBootstrap {
		return true
	}
	for _, a := range toolkitAreas {
		if area == "toolkit-lib "+a.dir {
			return a.diff
		}
	}
	return false
}

// keepContent reports whether the report reads a file's contents, not only its hash.
func keepContent(name string) bool {
	a := classify(name)
	return name == yarnLock || a == areaRegistry || a == areaSchema || diffed(a)
}

// areaOrder returns the rank of an area in the body: the fixed areas, then toolkit-lib's in index.ts's order, then the other packages.
func areaOrder(area string) int {
	order := []string{areaRegistry, areaSchema, areaBootstrap, "toolkit-lib exports"}
	for _, a := range toolkitAreas {
		order = append(order, "toolkit-lib "+a.dir)
	}
	order = append(order, "toolkit-lib engine")
	order = append(order, portedPackages[1:]...)
	order = append(order, areaFixtures, areaLicensing)
	if i := slices.Index(order, area); i >= 0 {
		return i
	}
	return len(order)
}

// fileChange is one file that differs between two snapshots.
type fileChange struct {
	Path string
	Kind string // "added", "removed" or "modified"
}

// changes is what differs between two snapshots of upstream, the earlier one first.
type changes struct {
	Areas     map[string][]fileChange // the watched areas that changed, and their files, sorted by path
	Unwatched int                     // the number of changed files in no watched area

	Registry  registryDiff // set when the registry changed
	Revision  [2]string    // the cloud assembly schema's revision, before and after
	Bootstrap [2]string    // the bootstrap template's version, before and after
	Deps      []depChange  // the watched dependencies whose resolved versions changed
	Diffs     map[string]string
}

// watched reports whether anything watched changed; a release for which it doesn't is reported in an issue opened closed (L.7-D6).
func (c *changes) watched() bool {
	return len(c.Areas) > 0 || len(c.Deps) > 0
}

// compare compares two snapshots of upstream, the earlier one first.
func compare(old, cur *snapshot) *changes {
	c := &changes{Areas: map[string][]fileChange{}, Diffs: map[string]string{}}
	names := maps.Clone(old.hashes)
	maps.Copy(names, cur.hashes)
	for _, name := range slices.Sorted(maps.Keys(names)) {
		h0, inOld := old.hashes[name]
		h1, inCur := cur.hashes[name]
		kind := "modified"
		switch {
		case !inOld:
			kind = "added"
		case !inCur:
			kind = "removed"
		case h0 == h1:
			continue
		}
		if name == yarnLock {
			continue // watched through the versions it resolves, below
		}
		area := classify(name)
		if area == "" {
			c.Unwatched++
			continue
		}
		c.Areas[area] = append(c.Areas[area], fileChange{Path: name, Kind: kind})
		if diffed(area) {
			c.Diffs[name] = unified(old.files[name], cur.files[name], name)
		}
	}
	if _, ok := c.Areas[areaRegistry]; ok {
		c.Registry = diffRegistry(old.files[codes.UpstreamPath], cur.files[codes.UpstreamPath])
	}
	c.Revision = [2]string{schemaRevision(old.files[versionFile]), schemaRevision(cur.files[versionFile])}
	c.Bootstrap = [2]string{bootstrapVersion(old.files[bootstrapFile]), bootstrapVersion(cur.files[bootstrapFile])}
	for _, dep := range watchedDeps {
		before, after := resolved(old.files[yarnLock], dep), resolved(cur.files[yarnLock], dep)
		if !slices.Equal(before, after) {
			c.Deps = append(c.Deps, depChange{Name: dep, Before: before, After: after})
		}
	}
	return c
}

// registryDiff is how the message registry's entries changed.
type registryDiff struct {
	Added, Removed []codes.Entry
	Changed        []entryChange
	Err            string // why the registry could not be parsed, which is itself the finding
}

// entryChange is one code whose entry changed.
type entryChange struct {
	Code   string
	Fields []string // each "field: before → after"
}

// diffRegistry compares two message registries through the parser that generates the message codes.
func diffRegistry(old, cur []byte) registryDiff {
	a, err := codes.Parse(old)
	if err != nil {
		return registryDiff{Err: "the earlier registry: " + err.Error()}
	}
	b, err := codes.Parse(cur)
	if err != nil {
		return registryDiff{Err: err.Error()}
	}
	byCode := func(es []codes.Entry) map[string]codes.Entry {
		m := map[string]codes.Entry{}
		for _, e := range es {
			m[e.Code] = e
		}
		return m
	}
	ma, mb := byCode(a), byCode(b)
	var d registryDiff
	for _, e := range a {
		if _, ok := mb[e.Code]; !ok {
			d.Removed = append(d.Removed, e)
		}
	}
	for _, e := range b {
		prev, ok := ma[e.Code]
		if !ok {
			d.Added = append(d.Added, e)
			continue
		}
		var fields []string
		for _, f := range []struct{ name, before, after string }{
			{"level", prev.Maker, e.Maker},
			{"payload", prev.Payload, e.Payload},
			{"description", prev.Description, e.Description},
		} {
			if f.before != f.after {
				fields = append(fields, fmt.Sprintf("%s: %s → %s", f.name, orNone(f.before), orNone(f.after)))
			}
		}
		if fields != nil {
			d.Changed = append(d.Changed, entryChange{Code: e.Code, Fields: fields})
		}
	}
	return d
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// schemaRevision returns the revision version.json records, or "" if it can't be read.
func schemaRevision(b []byte) string {
	var v struct {
		Revision int `json:"revision"`
	}
	if b == nil || json.Unmarshal(b, &v) != nil || v.Revision == 0 {
		return ""
	}
	return strconv.Itoa(v.Revision)
}

var bootstrapVersionRE = regexp.MustCompile(`(?m)^  BootstrapVersion:\n(?:    .*\n)*?    Value: '(\d+)'$`)

// bootstrapVersion returns the value of the bootstrap template's BootstrapVersion output, or "" if it has none (bootstrap-template.yaml:837-840).
func bootstrapVersion(b []byte) string {
	if m := bootstrapVersionRE.FindSubmatch(b); m != nil {
		return string(m[1])
	}
	return ""
}

// depChange is a watched dependency whose resolved versions changed.
type depChange struct {
	Name          string
	Before, After []string
}

// resolved returns the versions yarn.lock resolves pkg to, sorted, from entries such as:
//
//	"mime@npm:^2":
//	  version: 2.6.0
func resolved(lock []byte, pkg string) []string {
	var versions []string
	match := false
	for line := range bytes.Lines(lock) {
		l := strings.TrimRight(string(line), "\r\n")
		switch {
		case l != "" && l[0] != ' ' && l[0] != '#':
			match = false
			for spec := range strings.SplitSeq(l, ",") {
				if strings.HasPrefix(strings.Trim(strings.TrimSpace(spec), `"`), pkg+"@") {
					match = true
				}
			}
		case match && strings.HasPrefix(l, "  version: "):
			v := strings.Trim(strings.TrimPrefix(l, "  version: "), `"`)
			if !slices.Contains(versions, v) {
				versions = append(versions, v)
			}
		}
	}
	slices.Sort(versions)
	return versions
}
