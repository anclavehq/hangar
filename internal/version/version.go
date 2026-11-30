package version

import "runtime/debug"

var stamped string

func String() string {
	if stamped != "" {
		return stamped
	}

	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "dev"
}
