package buildinfo

import (
	"runtime/debug"
	"testing"
)

func TestResolve(t *testing.T) {
	const commit = "f913bb3"
	source := &debug.BuildInfo{
		Main:     debug.Module{Path: modulePath, Version: "(devel)"},
		Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: commit}},
	}
	installed := &debug.BuildInfo{Main: debug.Module{Path: modulePath, Version: "v0.4.0"}}
	embedded := &debug.BuildInfo{Deps: []*debug.Module{{Path: modulePath, Version: "v0.4.0"}}}
	replaced := &debug.BuildInfo{Deps: []*debug.Module{{Path: modulePath, Version: "v0.4.0", Replace: &debug.Module{Path: "../holgut"}}}}
	for _, tc := range []struct {
		name                       string
		info                       *debug.BuildInfo
		release, version, revision string
	}{
		{name: "missing", version: "devel"},
		{name: "source", info: source, version: "devel", revision: commit},
		{name: "release", info: source, release: "v0.4.0", version: "v0.4.0", revision: commit},
		{name: "installed", info: installed, version: "v0.4.0"},
		{name: "embedded", info: embedded, version: "v0.4.0"},
		{name: "replaced", info: replaced, version: "devel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if v, rev := resolve(tc.info, tc.release); v != tc.version || rev != tc.revision {
				t.Fatalf("resolve = (%q, %q), want (%q, %q)", v, rev, tc.version, tc.revision)
			}
		})
	}
}
