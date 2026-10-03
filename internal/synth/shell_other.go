//go:build !unix && !windows

package synth

import (
	"context"
	"os/exec"
)

// shellCommand returns a command that runs commandLine with /bin/sh.
func shellCommand(ctx context.Context, commandLine string, _ map[string]string) *exec.Cmd {
	return exec.CommandContext(ctx, "/bin/sh", "-c", commandLine)
}
