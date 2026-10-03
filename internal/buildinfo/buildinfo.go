// Package buildinfo reports which version of this module a binary was built with, for the places the toolkit names itself: the CDK_TOOLKIT_VERSION a CDK app gets, and the AWS user agent.
package buildinfo

import (
	"runtime/debug"
	"strings"
)

// ModulePath is this module's path.
const ModulePath = "github.com/asteroid-computing/aws-cdk-toolkit"

// Version returns this module's version, without its "v", as the binary was built with it, or "(unknown)" when the build doesn't record one.
func Version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "(unknown)"
	}
	mod := &info.Main
	for _, d := range info.Deps {
		if d.Path == ModulePath {
			mod = d
		}
	}
	if mod.Path != ModulePath || mod.Version == "" {
		return "(unknown)"
	}
	return strings.TrimPrefix(mod.Version, "v")
}
