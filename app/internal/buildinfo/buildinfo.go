package buildinfo

import (
	"runtime"
	"strconv"
	"strings"
)

// Version and Commit are stamped at release build time via -ldflags.
var (
	Version = "dev"
	Commit  = ""
)

// Info describes the running Hush executable.
type Info struct {
	Version string `json:"version"`
	Commit  string `json:"commit,omitempty"`
	Release bool   `json:"release"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
}

// Current returns the stamped build identity of this executable.
func Current() Info {
	return Info{
		Version: NormalizeVersion(Version),
		Commit:  strings.TrimSpace(Commit),
		Release: isReleaseBuild,
		OS:      runtime.GOOS,
		Arch:    runtime.GOARCH,
	}
}

// IsRelease reports whether this executable was built with -tags hush_release.
func IsRelease() bool {
	return isReleaseBuild
}

// Semver represents a strict stable MAJOR.MINOR.PATCH version.
type Semver struct {
	Major int
	Minor int
	Patch int
}

// ParseSemver parses a strict v?MAJOR.MINOR.PATCH version string.
// Prerelease suffixes, build metadata, and leading zeros are rejected so
// stable release comparisons match .github/workflows/release.yml.
func ParseSemver(raw string) (Semver, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return Semver{}, false
	}
	s = strings.TrimPrefix(s, "v")
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return Semver{}, false
	}
	var nums [3]int
	for i, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return Semver{}, false
		}
		for j := 0; j < len(part); j++ {
			if part[j] < '0' || part[j] > '9' {
				return Semver{}, false
			}
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			return Semver{}, false
		}
		nums[i] = n
	}
	return Semver{Major: nums[0], Minor: nums[1], Patch: nums[2]}, true
}

// NormalizeVersion returns "vMAJOR.MINOR.PATCH" for valid semver inputs,
// trimmed raw text otherwise, or "dev" when empty.
func NormalizeVersion(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "dev"
	}
	if sv, ok := ParseSemver(s); ok {
		return "v" + strconv.Itoa(sv.Major) + "." + strconv.Itoa(sv.Minor) + "." + strconv.Itoa(sv.Patch)
	}
	return s
}

// CompareSemver compares two strict semver versions. It returns -1 if a < b,
// 0 if a == b, +1 if a > b, and ok=false if either input is not strict semver.
func CompareSemver(a, b string) (int, bool) {
	sa, okA := ParseSemver(a)
	sb, okB := ParseSemver(b)
	if !okA || !okB {
		return 0, false
	}
	switch {
	case sa.Major != sb.Major:
		if sa.Major < sb.Major {
			return -1, true
		}
		return 1, true
	case sa.Minor != sb.Minor:
		if sa.Minor < sb.Minor {
			return -1, true
		}
		return 1, true
	case sa.Patch != sb.Patch:
		if sa.Patch < sb.Patch {
			return -1, true
		}
		return 1, true
	default:
		return 0, true
	}
}
