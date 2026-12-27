package watchlist

import (
	"io/fs"
	"syscall"
)

func identityOf(info fs.FileInfo) identity {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return identity{st.Ino, st.Ctimespec.Nano(), uint64(st.Nlink), st.Size}
	}
	return identity{}
}
