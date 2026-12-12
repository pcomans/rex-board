package commands

import (
	"runtime/debug"
	"testing"
)

func TestVersion(t *testing.T) {
	rev := []debug.BuildSetting{{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: "abc1234def5678"}, {Key: "vcs.modified", Value: "false"}}
	dirty := []debug.BuildSetting{{Key: "vcs.revision", Value: "abc1234def5678"}, {Key: "vcs.modified", Value: "true"}}
	for _, c := range []struct {
		version  string
		settings []debug.BuildSetting
		want     string
	}{
		{"v0.1.0", rev, "rex-board v0.1.0 (abc1234)"},
		{"v0.1.1-0.20261204153000-abc1234def56", rev, "rex-board v0.1.1-0.20261204153000-abc1234def56 (abc1234)"},
		{"v0.1.1-0.20261204153000-abc1234def56+dirty", dirty, "rex-board v0.1.1-0.20261204153000-abc1234def56 (abc1234, dirty)"},
		{"(devel)", nil, "rex-board (devel)"},
		{"", nil, "rex-board (devel)"},
	} {
		info := &debug.BuildInfo{Main: debug.Module{Version: c.version}, Settings: c.settings}
		if got := version(info); got != c.want {
			t.Errorf("%q: %q; want %q", c.version, got, c.want)
		}
	}
}
