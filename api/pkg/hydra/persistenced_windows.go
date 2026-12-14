//go:build windows

package hydra

import "os"

// dirDeleted: Hydra only runs on Linux; Windows builds just need to compile.
func dirDeleted(os.FileInfo) bool { return false }
