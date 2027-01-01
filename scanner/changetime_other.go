//go:build !linux && !darwin

package scanner

import "os"

// changeTime has no portable source here, so size and modification time decide.
func changeTime(os.FileInfo) int64 { return 0 }
