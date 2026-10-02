package toolkit

import (
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/lock"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

func testServices() (services, *toolkittest.Recorder) {
	rec := &toolkittest.Recorder{}
	return services{io: iohelper.New(rec, iohost.ActionSynth)}, rec
}

func TestFromAssemblyDirectory(t *testing.T) {
	dir := fixtures.CloudAssembly(t, "stages")
	sv, _ := testServices()
	a, err := FromAssemblyDirectory(dir, AssemblyDirectoryOptions{}).produce(t.Context(), sv)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(a.StacksRecursively()); got != 4 {
		t.Errorf("stages has %d stacks, want 4", got)
	}
	if _, err := lock.Write(dir); err == nil {
		t.Error("the assembly is not read-locked")
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	l, err := lock.Write(dir)
	if err != nil {
		t.Fatalf("still locked after Close: %v", err)
	}
	l.Release()

	if _, err := FromAssemblyDirectory(fixtures.CloudAssembly(t, "assembly-missing-context"), AssemblyDirectoryOptions{}).produce(t.Context(), sv); err == nil {
		t.Error("an assembly with missing context loaded")
	}
	a, err = FromAssemblyDirectory(fixtures.CloudAssembly(t, "assembly-missing-context"), AssemblyDirectoryOptions{AllowMissingContext: true}).produce(t.Context(), sv)
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
}
