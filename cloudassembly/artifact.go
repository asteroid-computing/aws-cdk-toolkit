package cloudassembly

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// Artifact is one artifact of an [Assembly]: a [*Stack], [*AssetManifestArtifact], [*TreeArtifact] or [*NestedAssemblyArtifact].
// Use a type switch to tell them apart.
type Artifact interface {
	// Info returns what every artifact has.
	Info() *ArtifactInfo

	artifact()
}

// ArtifactInfo is what every artifact has: upstream's CloudArtifact.
// Each artifact type embeds it.
type ArtifactInfo struct {
	// Assembly is the assembly the artifact belongs to.
	Assembly *Assembly

	// ID is the artifact's ID, its key in the manifest.
	ID string

	// Manifest is the artifact's entry in the manifest, as it is on disk.
	Manifest ArtifactManifest

	// Dependencies are the artifacts, in the same assembly, that this one depends on.
	Dependencies []Artifact

	// Metadata are the metadata entries of the artifact's constructs, keyed by construct path: those in the manifest's AdditionalMetadataFile first, then those in the manifest itself.
	Metadata OrderedMap[[]MetadataEntry]

	// Messages are the annotations among the Metadata, in order.
	Messages []SynthesisMessage
}

// Info returns a.
func (a *ArtifactInfo) Info() *ArtifactInfo {
	return a
}

func (*ArtifactInfo) artifact() {}

// HierarchicalID returns the artifact's display name, or its ID if it has none.
// Stack selection matches patterns against it.
func (a *ArtifactInfo) HierarchicalID() string {
	if a.Manifest.DisplayName != "" {
		return a.Manifest.DisplayName
	}
	return a.ID
}

// SynthesisMessageLevel is the level of an annotation.
type SynthesisMessageLevel string

// The annotation levels.
const (
	SynthesisMessageInfo    SynthesisMessageLevel = "info"
	SynthesisMessageWarning SynthesisMessageLevel = "warning"
	SynthesisMessageError   SynthesisMessageLevel = "error"
)

// SynthesisMessage is an annotation a construct added during synthesis: a metadata entry of type [MetadataTypeInfo], [MetadataTypeWarning] or [MetadataTypeError].
type SynthesisMessage struct {
	Level SynthesisMessageLevel

	// ID is the path of the construct the annotation is on.
	ID string

	Entry MetadataEntry
}

var messageLevels = map[string]SynthesisMessageLevel{
	MetadataTypeInfo:    SynthesisMessageInfo,
	MetadataTypeWarning: SynthesisMessageWarning,
	MetadataTypeError:   SynthesisMessageError,
}

// newArtifact makes the artifact for one manifest entry, or returns nil for a type this package does not model.
func newArtifact(a *Assembly, id string, m ArtifactManifest, opts LoadOptions) (Artifact, error) {
	info, err := newArtifactInfo(a, id, m)
	if err != nil {
		return nil, err
	}
	switch m.Type {
	case ArtifactTypeStack:
		return newStack(info)
	case ArtifactTypeAssetManifest:
		return newAssetManifestArtifact(info)
	case ArtifactTypeTree:
		return newTreeArtifact(info)
	case ArtifactTypeNestedAssembly:
		return newNestedAssemblyArtifact(info, opts)
	}
	return nil, nil
}

func newArtifactInfo(a *Assembly, id string, m ArtifactManifest) (ArtifactInfo, error) {
	info := ArtifactInfo{Assembly: a, ID: id, Manifest: m}
	if m.AdditionalMetadataFile != "" {
		b, err := os.ReadFile(filepath.Join(a.Dir, m.AdditionalMetadataFile))
		if err != nil {
			return info, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: fmt.Sprintf("reading the metadata of artifact %s", id), Err: err}
		}
		if err := json.Unmarshal(b, &info.Metadata); err != nil {
			return info, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: fmt.Sprintf("decoding %s", m.AdditionalMetadataFile), Err: err}
		}
	}
	for path, entries := range m.Metadata.All() {
		existing, _ := info.Metadata.Get(path)
		info.Metadata.Set(path, append(existing, entries...))
	}
	for path, entries := range info.Metadata.All() {
		for _, e := range entries {
			if level, ok := messageLevels[e.Type]; ok {
				info.Messages = append(info.Messages, SynthesisMessage{Level: level, ID: path, Entry: e})
			}
		}
	}
	return info, nil
}

// malformed returns the error for an artifact whose manifest entry breaks a rule upstream enforces at load.
func malformed(format string, args ...any) error {
	return &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: fmt.Sprintf(format, args...)}
}

// Stack is a CloudFormation stack artifact: upstream's CloudFormationStackArtifact.
type Stack struct {
	ArtifactInfo

	// StackName is the name of the stack in CloudFormation: the manifest's, or the artifact ID when the manifest has none.
	StackName string

	// TemplateFile is the stack's template, a file in the assembly directory.
	TemplateFile string
}

func newStack(info ArtifactInfo) (*Stack, error) {
	p, err := info.Manifest.StackProperties()
	if err != nil {
		return nil, malformed("invalid CloudFormation stack artifact %s: %v", info.ID, err)
	}
	if p.TemplateFile == "" {
		return nil, malformed("invalid CloudFormation stack artifact %s: missing \"templateFile\" property in cloud assembly manifest", info.ID)
	}
	if info.Manifest.Environment == "" {
		return nil, malformed("invalid CloudFormation stack artifact %s: missing environment", info.ID)
	}
	s := &Stack{ArtifactInfo: info, StackName: p.StackName, TemplateFile: p.TemplateFile}
	if s.StackName == "" {
		s.StackName = info.ID
	}
	return s, nil
}

// AssetManifestArtifact is an asset manifest artifact: upstream's AssetManifestArtifact.
type AssetManifestArtifact struct {
	ArtifactInfo

	// File is the asset manifest's path: the manifest's, resolved against the assembly directory unless it is absolute.
	File string

	// RequiresBootstrapStackVersion is the lowest bootstrap stack version the assets can be published with, or 0 for any.
	RequiresBootstrapStackVersion int

	// BootstrapStackVersionSSMParameter is the SSM parameter that holds the bootstrap stack version.
	BootstrapStackVersionSSMParameter string
}

func newAssetManifestArtifact(info ArtifactInfo) (*AssetManifestArtifact, error) {
	p, err := info.Manifest.AssetManifestProperties()
	if err != nil {
		return nil, malformed("invalid asset manifest artifact %s: %v", info.ID, err)
	}
	if p.File == "" {
		return nil, malformed("invalid asset manifest artifact %s: missing \"file\" property", info.ID)
	}
	return &AssetManifestArtifact{
		ArtifactInfo:                      info,
		File:                              resolve(info.Assembly.Dir, p.File),
		RequiresBootstrapStackVersion:     p.RequiresBootstrapStackVersion,
		BootstrapStackVersionSSMParameter: p.BootstrapStackVersionSSMParameter,
	}, nil
}

// ReadManifest reads and decodes the asset manifest.
func (a *AssetManifestArtifact) ReadManifest() (AssetManifest, error) {
	var m AssetManifest
	b, err := os.ReadFile(a.File)
	if err != nil {
		return m, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "reading asset manifest", Err: err}
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "decoding " + a.File, Err: err}
	}
	return m, nil
}

// TreeArtifact is the construct tree artifact: upstream's TreeCloudArtifact.
type TreeArtifact struct {
	ArtifactInfo

	// File is the construct tree, a file in the assembly directory.
	File string
}

func newTreeArtifact(info ArtifactInfo) (*TreeArtifact, error) {
	p, err := info.Manifest.TreeProperties()
	if err != nil {
		return nil, malformed("invalid tree artifact %s: %v", info.ID, err)
	}
	if p.File == "" {
		return nil, malformed("invalid tree artifact %s: missing \"file\" property", info.ID)
	}
	return &TreeArtifact{ArtifactInfo: info, File: p.File}, nil
}

// NestedAssemblyArtifact is an assembly nested in another, such as a Stage: upstream's NestedCloudAssemblyArtifact.
type NestedAssemblyArtifact struct {
	ArtifactInfo

	// DirectoryName is the nested assembly's directory, relative to the parent assembly's.
	DirectoryName string

	// DisplayName is the nested assembly's display name, or the artifact ID when the manifest has none.
	DisplayName string

	// Nested is the nested assembly, loaded with the same options as its parent.
	Nested *Assembly
}

func newNestedAssemblyArtifact(info ArtifactInfo, opts LoadOptions) (*NestedAssemblyArtifact, error) {
	p, err := info.Manifest.NestedAssemblyProperties()
	if err != nil {
		return nil, malformed("invalid nested assembly artifact %s: %v", info.ID, err)
	}
	if p.DirectoryName == "" {
		// Upstream fails here too, in path.join; loading the parent's own directory again would never end.
		return nil, malformed("invalid nested assembly artifact %s: missing \"directoryName\" property", info.ID)
	}
	n := &NestedAssemblyArtifact{ArtifactInfo: info, DirectoryName: p.DirectoryName, DisplayName: p.DisplayName}
	if n.DisplayName == "" {
		n.DisplayName = info.ID
	}
	if n.Nested, err = Load(filepath.Join(info.Assembly.Dir, p.DirectoryName), opts); err != nil {
		return nil, err
	}
	return n, nil
}

// resolve returns path resolved against dir, as Node's path.resolve does: path itself if it is absolute.
func resolve(dir, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(dir, path)
}
