package setup

import (
	"os/exec"
	"path/filepath"
	"strings"
)

// dfMount returns the mount point of the volume holding path, using /bin/df
// because Go has no portable way to read a path's mount table. An empty string
// means "unknown"; callers then treat the volume as ordinary.
func dfMount(path string) (string, error) {
	// -P gives one line per filesystem; the last field is the mount point.
	// Paths with spaces are not escaped in -P output on macOS, so read the
	// whole remainder of the line after the fourth field.
	out, err := exec.Command("/bin/df", "-P", path).Output()
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) < 2 {
		return "", nil
	}
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 6 {
		return "", nil
	}
	// Recover the mount point including any spaces: it starts after the
	// fifth whitespace-delimited field.
	line := lines[len(lines)-1]
	offset := 0
	for i := 0; i < 5; i++ {
		idx := strings.Index(line[offset:], fields[i])
		if idx < 0 {
			return "", nil
		}
		offset += idx + len(fields[i])
	}
	mount := strings.TrimSpace(line[offset:])
	return filepath.Clean(mount), nil
}
