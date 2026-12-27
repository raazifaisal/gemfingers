//go:build !darwin && !linux

package watchlist

import "io/fs"

func identityOf(fs.FileInfo) identity { return identity{} }
