// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

// Package spec generates internal/spec's table of CloudFormation resource facts from @aws-cdk/aws-service-spec, the database upstream's template diff loads (J.1).
//
// The diff reads two things from the database, and nothing else: each top-level property's causesReplacement, and the scrutinizable value of each resource and each top-level property (cloudformation-diff's diff/index.ts and diff/types.ts).
// The table holds those for every resource type and every top-level property, flagged or not, because upstream gives a changed property it knows WILL_UPDATE and one it doesn't NO_CHANGE (J.1-D2).
//
// The version is the one yarn.lock resolves at the pinned upstream commit, which is the copy the pinned CDK CLI bundles, so the port's diffs see what cdk diff sees (J.1-D1).
// The tarball is checked against the registry's integrity hash, which the table's header records, and its licence must be Apache-2.0 (J.1-D7).
package spec

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/upstream"
)

const (
	// Package is the npm package the table is extracted from.
	Package = "@aws-cdk/aws-service-spec"

	// TablePath is where the table lives, relative to the repository root.
	TablePath = "internal/spec/resources.tsv"

	// YarnLockPath is upstream's lockfile, relative to its repository root.
	YarnLockPath = "yarn.lock"

	// License is the licence the package must declare.
	License = "Apache-2.0"
)

// Version returns the version of [Package] that a yarn.lock resolves.
// It fails unless the lockfile has exactly one entry for the package.
func Version(lock []byte) (string, error) {
	return LockedVersion(lock, Package)
}

// LockedVersion returns the version of the npm package pkg that a yarn.lock resolves.
// It fails unless the lockfile has exactly one entry for the package.
func LockedVersion(lock []byte, pkg string) (string, error) {
	return lockedVersion(lock, pkg, func(line string) bool { return strings.HasPrefix(line, `"`+pkg+"@") })
}

// DescriptorVersion returns the version a yarn.lock resolves the descriptor to, such as "picomatch@npm:^4": a package and the range a dependent asks for, which picks one entry where the package has several.
// It fails unless exactly one entry lists the descriptor.
func DescriptorVersion(lock []byte, descriptor string) (string, error) {
	return lockedVersion(lock, descriptor, func(line string) bool {
		list := strings.Trim(strings.TrimSuffix(line, ":"), `"`)
		return slices.Contains(strings.Split(list, ", "), descriptor)
	})
}

// lockedVersion returns the version of the one yarn.lock entry whose descriptor line inEntry reports true for; what names the entries, for the error.
func lockedVersion(lock []byte, what string, inEntry func(line string) bool) (string, error) {
	var versions []string
	in := false
	sc := bufio.NewScanner(bytes.NewReader(lock))
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, " ") {
			// An entry's descriptor line, which may list several descriptors.
			in = inEntry(line)
			continue
		}
		if v, ok := strings.CutPrefix(line, "  version: "); ok && in {
			versions = append(versions, strings.Trim(v, `"`))
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	if len(versions) != 1 {
		return "", fmt.Errorf("yarn.lock resolves %s to %d versions %q, want exactly one", what, len(versions), versions)
	}
	return versions[0], nil
}

// TableVersion returns the version of [Package] that a table's header says it was generated from.
func TableVersion(table []byte) (string, error) {
	first, _, _ := bytes.Cut(table, []byte("\n"))
	_, rest, ok := bytes.Cut(first, []byte(" from "+Package+"@"))
	if !ok {
		return "", fmt.Errorf("%s's header names no version of %s", TablePath, Package)
	}
	version, _, _ := bytes.Cut(rest, []byte(","))
	return string(version), nil
}

// Integrity returns the npm integrity string of a tarball: "sha512-" and the base64 of its SHA-512.
func Integrity(tgz []byte) string {
	sum := sha512.Sum512(tgz)
	return "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
}

// database is the part of db.json the table needs.
type database struct {
	Schema struct {
		Resource struct {
			Entities []struct {
				CloudFormationType string `json:"cloudFormationType"`
				Scrutinizable      string `json:"scrutinizable"`
				Properties         map[string]struct {
					CausesReplacement string `json:"causesReplacement"`
					Scrutinizable     string `json:"scrutinizable"`
				} `json:"properties"`
			} `json:"entities"`
		} `json:"resource"`
	} `json:"schema"`
}

// Table returns the table, extracted from the package's gzipped npm tarball, tgz, at version, which yarn.lock resolves at repository@commit; and the resource types the database has more than once, of which the first is kept, as upstream's lookup keeps it.
// The tarball must match integrity, the registry's, and declare [License].
//
// The table is UTF-8 text: three header lines starting with "#", then one tab-separated line for each resource type, "<type>\t*\t-\t<scrutiny>", and one for each of its top-level properties, "<type>\t<property>\t<causesReplacement>\t<scrutiny>", sorted.
// A field the database doesn't have is "-", so that no line ends in whitespace an editor would strip, and every other value is the database's, "None" included.
func Table(tgz []byte, version, integrity, repository, commit string) ([]byte, []string, error) {
	if got := Integrity(tgz); got != integrity {
		return nil, nil, fmt.Errorf("%s@%s tarball has integrity %s, want the registry's %s", Package, version, got, integrity)
	}
	files, err := upstream.ReadFiles(bytes.NewReader(tgz), "package.json", "db.json.gz")
	if err != nil {
		return nil, nil, fmt.Errorf("%s@%s: %w", Package, version, err)
	}
	var pkg struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		License string `json:"license"`
	}
	if err := json.Unmarshal(files["package.json"], &pkg); err != nil {
		return nil, nil, fmt.Errorf("%s@%s package.json: %w", Package, version, err)
	}
	if pkg.Name != Package || pkg.Version != version {
		return nil, nil, fmt.Errorf("tarball is %s@%s, want %s@%s", pkg.Name, pkg.Version, Package, version)
	}
	if pkg.License != License {
		return nil, nil, fmt.Errorf("%s@%s is licensed %q, want %s", Package, version, pkg.License, License)
	}
	gz, err := gzip.NewReader(bytes.NewReader(files["db.json.gz"]))
	if err != nil {
		return nil, nil, fmt.Errorf("%s@%s db.json.gz: %w", Package, version, err)
	}
	raw, err := io.ReadAll(gz)
	if err != nil {
		return nil, nil, fmt.Errorf("%s@%s db.json.gz: %w", Package, version, err)
	}
	var db database
	if err := json.Unmarshal(raw, &db); err != nil {
		return nil, nil, fmt.Errorf("%s@%s db.json: %w", Package, version, err)
	}

	var rows [][4]string
	var duplicates []string
	seen := map[string]bool{}
	for _, r := range db.Schema.Resource.Entities {
		if r.CloudFormationType == "" {
			return nil, nil, errors.New("db.json has a resource with no cloudFormationType")
		}
		if seen[r.CloudFormationType] {
			duplicates = append(duplicates, r.CloudFormationType)
			continue
		}
		seen[r.CloudFormationType] = true
		if r.Scrutinizable == "-" {
			return nil, nil, fmt.Errorf("db.json gives %s the scrutiny \"-\", which the table writes for none", r.CloudFormationType)
		}
		rows = append(rows, [4]string{r.CloudFormationType, "*", "-", field(r.Scrutinizable)})
		for name, p := range r.Properties {
			if p.CausesReplacement == "-" || p.Scrutinizable == "-" {
				return nil, nil, fmt.Errorf("db.json gives %s.%s the value \"-\", which the table writes for none", r.CloudFormationType, name)
			}
			rows = append(rows, [4]string{r.CloudFormationType, name, field(p.CausesReplacement), field(p.Scrutinizable)})
		}
	}
	if len(rows) == 0 {
		return nil, nil, errors.New("db.json has no resources")
	}
	slices.SortFunc(rows, func(a, b [4]string) int { return cmp.Or(strings.Compare(a[0], b[0]), strings.Compare(a[1], b[1])) })

	var out bytes.Buffer
	fmt.Fprintf(&out, "# Generated by \"./walle upstream spec\" from %s@%s, the version yarn.lock resolves at %s@%s. DO NOT EDIT.\n", Package, version, repository, commit)
	fmt.Fprintf(&out, "# Integrity: %s\n", integrity)
	fmt.Fprintf(&out, "# License: %s. See README.md.\n", pkg.License)
	for _, row := range rows {
		for _, f := range row {
			if strings.ContainsAny(f, "\t\n\r") {
				return nil, nil, fmt.Errorf("db.json value %q, of %s, holds a tab or line break", f, row[0])
			}
		}
		out.WriteString(strings.Join(row[:], "\t") + "\n")
	}
	return out.Bytes(), duplicates, nil
}

// field returns a value as the table writes it: "-" for none.
func field(v string) string {
	if v == "" {
		return "-"
	}
	return v
}

// CheckHeader fails unless table's header says it was generated at repository@commit, so that moving the baseline without regenerating the table fails ./walle check offline (J.1-D5).
func CheckHeader(table []byte, repository, commit string) error {
	first, _, _ := bytes.Cut(table, []byte("\n"))
	if !bytes.Contains(first, []byte(" at "+repository+"@"+commit+". ")) {
		return fmt.Errorf("%s was not generated at %s@%s; run ./walle upstream spec", TablePath, repository, commit)
	}
	return nil
}
