package files

import (
	"io/fs"
	"os"
)

const openFlags = 0

func linkCount(fs.FileInfo) uint64 { return 1 }

func keepGroup(*os.File, fs.FileInfo) {}

func copyTags(from, to *os.File) string { return "" }
