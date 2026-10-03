package synth

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
)

// TestFromAppFixtureApp synthesizes fixtures with the fixture app in internal/fixtures/apps, run as a CDK app, and checks the result is the assembly `./walle fixtures synth` wrote.
// It needs Node and takes minutes, so it runs only when SYNTH_FIXTURE_APP is set:
//
//	SYNTH_FIXTURE_APP=1 go test ./internal/synth -run FixtureApp
func TestFromAppFixtureApp(t *testing.T) {
	if os.Getenv("SYNTH_FIXTURE_APP") == "" {
		t.Skip("set SYNTH_FIXTURE_APP=1 to synthesize the fixture app, which needs Node")
	}
	apps, err := filepath.Abs("../fixtures/apps")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"stack-with-two-buckets", "stages"} {
		io, _ := newHelper()
		a, err := FromApp(t.Context(), io, AppOptions{
			App:        "go run . " + name,
			WorkingDir: apps,
			Outdir:     filepath.Join(t.TempDir(), "cdk.out"),
			Synth:      SynthOptions{DisableVersionReporting: true},
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		compareTrees(t, name, fixtures.CloudAssembly(t, name), a.Dir)
		a.Close()
	}
}

// compareTrees checks that dirs want and got hold the same files with the same contents, ignoring lock files.
func compareTrees(t *testing.T, name, want, got string) {
	t.Helper()
	files := func(dir string) []string {
		var out []string
		filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && !strings.HasSuffix(path, ".lock") {
				rel, _ := filepath.Rel(dir, path)
				out = append(out, rel)
			}
			return nil
		})
		return out
	}
	wantFiles, gotFiles := files(want), files(got)
	if !slices.Contains(wantFiles, "manifest.json") {
		t.Fatalf("%s: the committed fixture has no manifest.json: %q", name, wantFiles)
	}
	t.Logf("%s: comparing %d files", name, len(wantFiles))
	if !slices.Equal(wantFiles, gotFiles) {
		t.Errorf("%s: files = %q, want %q", name, gotFiles, wantFiles)
		return
	}
	for _, f := range wantFiles {
		w, _ := os.ReadFile(filepath.Join(want, f))
		g, _ := os.ReadFile(filepath.Join(got, f))
		if !bytes.Equal(w, g) {
			t.Errorf("%s: %s differs from the committed fixture", name, f)
		}
	}
}
