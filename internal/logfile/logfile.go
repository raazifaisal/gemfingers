// Package logfile writes log files that cannot fill the disk.
package logfile

import (
	"os"
	"path/filepath"
	"sync"

	"gemfingers/internal/sharedfile"
)

// MaxBytes is the size limit of one log file.
const MaxBytes = 5 << 20

// File is a log file with a size limit. When it is full it becomes <path>.1,
// which replaces the previous one, and a new file starts.
type File struct {
	Path string
	Max  int64 // Zero means MaxBytes.

	mu   sync.Mutex
	file *os.File
	size int64
}

// Write appends p. It implements io.Writer.
func (f *File) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	limit := f.Max
	if limit <= 0 {
		limit = MaxBytes
	}
	if err := f.openLocked(limit); err != nil {
		return 0, err
	}
	if f.size > 0 && f.size+int64(len(p)) > limit {
		f.closeLocked()
		if err := os.Rename(f.Path, f.Path+".1"); err != nil {
			return 0, err
		}
		if err := f.openLocked(limit); err != nil {
			return 0, err
		}
	}
	n, err := f.file.Write(p)
	f.size += int64(n)
	if err != nil {
		f.closeLocked()
	}
	return n, err
}

// Close closes the file. A later Write opens it again.
func (f *File) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closeLocked()
	return nil
}

func (f *File) openLocked(limit int64) error {
	if f.file != nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o700); err != nil {
		return err
	}
	// Versions without a limit left files of any size. Do not keep one as the backup.
	if info, err := os.Stat(f.Path); err == nil && info.Size() > limit {
		_ = os.Remove(f.Path)
	}
	file, err := sharedfile.Open(f.Path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return err
	}
	f.file, f.size = file, info.Size()
	return nil
}

func (f *File) closeLocked() {
	if f.file != nil {
		_ = f.file.Close()
		f.file = nil
	}
}
