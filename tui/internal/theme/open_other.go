//go:build !unix

package theme

import "os"

func openLocalThemeFile(root *os.Root, name string) (*os.File, error) {
	return root.Open(name)
}
