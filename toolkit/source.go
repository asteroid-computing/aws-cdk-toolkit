package toolkit

import (
	"context"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/synth"
)

// Source produces the cloud assembly an action works on: upstream's ICloudAssemblySource.
// Make one with [FromAssemblyDirectory].
//
// Its one method is unexported, so code outside this package cannot implement it; a source of one's own is a builder.
type Source interface {
	produce(ctx context.Context, s services) (*Assembly, error)
}

// services are what a source needs from the toolkit to produce an assembly.
type services struct {
	io *iohelper.Helper
}

// Assembly is a cloud assembly a [Source] produced.
// It holds a read lock on its directory, so that nothing synthesizes into the directory while it is in use, until Close.
type Assembly struct {
	*cloudassembly.Assembly

	a *synth.Assembly
}

func newAssembly(a *synth.Assembly) *Assembly {
	return &Assembly{Assembly: a.Assembly, a: a}
}

// Close releases the assembly's lock, and removes its directory if it was a temporary one.
// Closing again does nothing.
func (a *Assembly) Close() error {
	return a.a.Close()
}

// AssemblyDirectoryOptions are the options for [FromAssemblyDirectory].
// The zero value is upstream's default.
type AssemblyDirectoryOptions struct {
	// SkipVersionCheck loads an assembly whose schema version is newer than this module reads, which it may then not fully understand.
	SkipVersionCheck bool

	// AllowMissingContext accepts an assembly whose manifest still lists missing context, which would otherwise fail.
	AllowMissingContext bool
}

// FromAssemblyDirectory returns a source that reads the cloud assembly already in dir, such as a cdk.out, without synthesizing: upstream's fromAssemblyDirectory.
// It runs no lookups and needs no Node.
//
// Producing the assembly fails with a [cdkerr.Error] of Kind [cdkerr.KindLock] if something is synthesizing into dir, of Code [cdkerr.CodeAssemblyVersionMismatch] if the assembly is newer than this module reads, and of Kind [cdkerr.KindAssembly] if it cannot be loaded or still lists missing context.
func FromAssemblyDirectory(dir string, opts AssemblyDirectoryOptions) Source {
	return directorySource{dir: dir, opts: opts}
}

type directorySource struct {
	dir  string
	opts AssemblyDirectoryOptions
}

func (s directorySource) produce(ctx context.Context, sv services) (*Assembly, error) {
	a, err := synth.FromDirectory(ctx, sv.io, s.dir, synth.DirectoryOptions{SkipVersionCheck: s.opts.SkipVersionCheck, AllowMissingContext: s.opts.AllowMissingContext})
	if err != nil {
		return nil, err
	}
	return newAssembly(a), nil
}
