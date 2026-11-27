// Package version reports the build version of ozone's binaries.
package version

import "runtime/debug"

// Version is set at build time with
// -ldflags "-X github.com/nebuloss/ozone/internal/version.Version=v1.2.3".
var Version = ""

// String returns the version set at build time, or the module version and
// VCS revision recorded by the Go toolchain, or "dev".
func String() string {
	if Version != "" {
		return Version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	if v := info.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" && len(s.Value) >= 12 {
			return "dev-" + s.Value[:12]
		}
	}
	return "dev"
}
