package commands

import (
	"fmt"
	"runtime/debug"
	"strings"
)

// Version is rex-board's version and commit as Go stamped them into the
// build: "rex-board v0.1.0 (abc1234)", with ", dirty" if the build had
// uncommitted changes. Between tags the version is a pseudo-version.
func Version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "rex-board (unknown version)"
	}
	return version(info)
}

func version(info *debug.BuildInfo) string {
	v := strings.TrimSuffix(info.Main.Version, "+dirty") // said below
	if v == "" {
		v = "(devel)"
	}
	var rev string
	dirty := false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value[:min(7, len(s.Value))]
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	switch {
	case rev != "" && dirty:
		return fmt.Sprintf("rex-board %s (%s, dirty)", v, rev)
	case rev != "":
		return fmt.Sprintf("rex-board %s (%s)", v, rev)
	}
	return "rex-board " + v
}

// showVersion puts the version, dimmed, at the top of a panel.
func showVersion() { fmt.Printf("\x1b[2m%s\x1b[22m\n", Version()) }
