//go:build !windows

package install

func createHostShortcut(path string, info ShortcutInfo) error {
	return WriteShortcut(path, info)
}
