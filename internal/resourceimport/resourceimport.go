// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package resourceimport reads what a resource import brings into a stack: upstream's api/resource-import, its migrator and its importer.
//
// A migration creates a stack by importing the resources the file `cdk migrate` wrote names, before the stack is deployed as usual; [ReadMigrateFile] reads that file, and [StripForImport] gives the template the import submits.
// An import into a stack, the toolkit's Import action, compares the stack's deployed template with its synthesized one: [Discover] finds what the synthesized template adds, [FromMapping] or [Ask] works out each addition's identifier, and [Plan.TemplateWithAdditions] gives the template the import submits.
// The toolkit runs the import itself, through internal/deploy's change set steps.
//
// It departs from upstream's migrator:
//
//   - the file is the one the caller names, never migrate.json in the process's working directory;
//   - a file that is missing or malformed is an error, where upstream deploys as if there were none;
//   - the stripped template is a copy, so that what is read after the import is the synthesized template, where upstream strips the stack's cached template itself.
package resourceimport

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// MigrateFile is a resources file `cdk migrate` wrote: where the resources came from, and what to import.
type MigrateFile struct {
	// Path is the file's path, as the caller named it.
	Path string

	// Source is "localfile", or the ARN of the stack the resources were read from.
	Source string

	// Resources are the resources to import, never empty.
	Resources []types.ResourceToImport
}

// ReadMigrateFile reads and checks the resources file at path.
//
// It fails with a [cdkerr.KindToolkit] error naming the file when the file can't be read, isn't JSON, has no string Source, or has no Resources, or one that isn't an import entry: an object with a string ResourceType, a string LogicalResourceId and a ResourceIdentifier of strings.
// Upstream reads the same fields, and takes any failure to read them as no migration.
func ReadMigrateFile(path string) (*MigrateFile, error) {
	invalid := func(format string, args ...any) error {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("the migrate file %s %s", path, fmt.Sprintf(format, args...))}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("the migrate file %s doesn't exist", path), Err: err}
		}
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("reading the migrate file %s", path), Err: err}
	}
	var file struct {
		Source    any `json:"Source"`
		Resources any `json:"Resources"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: fmt.Sprintf("the migrate file %s isn't valid JSON", path), Err: err}
	}
	source, ok := file.Source.(string)
	if !ok {
		return nil, invalid("has no Source string")
	}
	list, ok := file.Resources.([]any)
	if !ok || len(list) == 0 {
		return nil, invalid("has no Resources to import")
	}
	out := &MigrateFile{Path: path, Source: source}
	for i, r := range list {
		entry, err := importEntry(r)
		if err != nil {
			return nil, invalid("has an invalid resource at index %d: %s", i, err)
		}
		out.Resources = append(out.Resources, entry)
	}
	return out, nil
}

// importEntry decodes one of a migrate file's Resources.
func importEntry(v any) (types.ResourceToImport, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return types.ResourceToImport{}, errors.New("it isn't an object")
	}
	resourceType, ok := m["ResourceType"].(string)
	if !ok || resourceType == "" {
		return types.ResourceToImport{}, errors.New("it has no ResourceType string")
	}
	logicalID, ok := m["LogicalResourceId"].(string)
	if !ok || logicalID == "" {
		return types.ResourceToImport{}, errors.New("it has no LogicalResourceId string")
	}
	identifier, ok := m["ResourceIdentifier"].(map[string]any)
	if !ok || len(identifier) == 0 {
		return types.ResourceToImport{}, errors.New("it has no ResourceIdentifier object")
	}
	ids := make(map[string]string, len(identifier))
	for k, v := range identifier {
		s, ok := v.(string)
		if !ok {
			return types.ResourceToImport{}, fmt.Errorf("its ResourceIdentifier's %s isn't a string", k)
		}
		ids[k] = s
	}
	return types.ResourceToImport{ResourceType: aws.String(resourceType), LogicalResourceId: aws.String(logicalID), ResourceIdentifier: ids}, nil
}

// ResourcesFor returns the resources to migrate into a stack in env: the file's resources when its Source is "localfile", or a stack ARN whose region and account are env's, and nil otherwise, as upstream's tryGetResources compares the fourth and fifth fields of the Source split at its colons.
func (f *MigrateFile) ResourcesFor(env cloudassembly.Environment) []types.ResourceToImport {
	fields := strings.Split(f.Source, ":")
	if fields[0] == "localfile" || (len(fields) > 4 && fields[3] == env.Region && fields[4] == env.Account) {
		return f.Resources
	}
	return nil
}

// StripForImport returns a copy of template without its CDKMetadata resource and its Outputs, which an import that creates a stack can't add: upstream's removeNonImportResources, without changing template.
// Parameters and Rules are kept.
func StripForImport(template *cfntemplate.Object) *cfntemplate.Object {
	out := cfntemplate.Clone(template).(*cfntemplate.Object)
	if r, ok := out.Get("Resources"); ok {
		if r, ok := r.(*cfntemplate.Object); ok {
			r.Delete("CDKMetadata")
		}
	}
	out.Delete("Outputs")
	return out
}
