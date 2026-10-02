//go:build unix

package toolkit

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"testing"
)

// shellApp is a CDK app written in shell: it records the context it was sent, and writes an empty assembly.
const shellApp = `printf '%s' "$CDK_CONTEXT_JSON" > "$CDK_OUTDIR/context.json" && printf '{"version": "54.0.0", "artifacts": {}}' > "$CDK_OUTDIR/manifest.json"`

func TestFromCdkApp(t *testing.T) {
	work := t.TempDir()
	writeTestFile(t, filepath.Join(work, "cdk.json"), `{"app": "x", "context": {"fromCdkJson": 1}}`)
	sv, _ := testServices()

	// By default the context comes from the app directory, as the CLI keeps it.
	a, err := FromCdkApp(shellApp, CdkAppOptions{WorkingDir: work, Synth: SynthOptions{DisableAssetStaging: true}}).produce(t.Context(), sv)
	if err != nil {
		t.Fatal(err)
	}
	got := sentContext(t, a)
	wantValue(t, got, "fromCdkJson", "1")
	wantValue(t, got, "aws:cdk:disable-asset-staging", "true")
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}

	store := MemoryContext(map[string]jsontext.Value{"fromStore": jsontext.Value(`"s"`)})
	a, err = FromCdkApp(shellApp, CdkAppOptions{WorkingDir: work, ContextStore: store}).produce(t.Context(), sv)
	if err != nil {
		t.Fatal(err)
	}
	got = sentContext(t, a)
	wantValue(t, got, "fromStore", `"s"`)
	wantValue(t, got, "fromCdkJson", "")
	a.Close()
}

func sentContext(t *testing.T, a *Assembly) map[string]jsontext.Value {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(a.Dir, "context.json"))
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]jsontext.Value
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c
}
