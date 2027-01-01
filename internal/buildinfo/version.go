package buildinfo

import "runtime/debug"

const modulePath = "github.com/TommyBlackrock/holgut"

// releaseVersion is set by the linker when building tagged release archives.
var releaseVersion string

// Holgut reports the version and, for a source build, the embedded VCS revision.
func Holgut() (version, revision string) {
	info, _ := debug.ReadBuildInfo()
	return resolve(info, releaseVersion)
}

func resolve(info *debug.BuildInfo, release string) (version, revision string) {
	version = "devel"
	if info != nil {
		if info.Main.Path == modulePath {
			if info.Main.Version != "" && info.Main.Version != "(devel)" {
				version = info.Main.Version
			}
			for _, setting := range info.Settings {
				if setting.Key == "vcs.revision" {
					revision = setting.Value
					break
				}
			}
		} else {
			for _, dep := range info.Deps {
				if dep.Path == modulePath && dep.Replace == nil && dep.Version != "" {
					version = dep.Version
					break
				}
			}
		}
	}
	if release != "" {
		version = release
	}
	return version, revision
}
