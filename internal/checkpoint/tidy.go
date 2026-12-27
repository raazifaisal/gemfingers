package checkpoint

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/sharedfile"
)

const (
	keepCount  = 200
	keepFor    = 30 * 24 * time.Hour
	tidyEvery  = 50
	storeLimit = 2 << 30
)

// tidy deletes old checkpoints. It runs with the first checkpoint, then with
// every 50th, and after 512 MB of new content. Deleting is cheap: "git prune"
// only removes loose files. The one step that writes much, a repack, runs only
// when the store is over its limit.
func (s *Store) tidy() error {
	removeOldStores(s.dir)
	list, err := s.list(refDir)
	if err != nil {
		return err
	}
	list, old := split(list, time.Now())
	if len(old) > 0 {
		if err := s.drop(old); err != nil {
			return err
		}
	}
	for len(list) > 1 && size(filepath.Join(s.dir, "objects")) > storeLimit {
		half := len(list) / 2
		if err := s.drop(list[half:]); err != nil {
			return err
		}
		if _, err := s.git.run(nil, "repack", "-a", "-d", "--quiet"); err != nil {
			return err
		}
		list = list[:half]
	}
	return s.tidyGit()
}

// split picks the checkpoints that stay: the newest ones by number, and before
// them the oldest one of each hour of the last day and of each day. So many
// small changes in a short time cannot push out everything that is older. The
// list starts with the newest one.
func split(list []Checkpoint, now time.Time) (keep, drop []Checkpoint) {
	slot := func(item Checkpoint) string {
		if now.Sub(item.Time) < 24*time.Hour {
			return item.Time.Format("2006-01-02 15")
		}
		return item.Time.Format("2006-01-02")
	}
	oldest := map[string]int{}
	for _, item := range list {
		oldest[slot(item)] = item.ID
	}
	for i, item := range list {
		if i == 0 || now.Sub(item.Time) < keepFor && (i < keepCount || oldest[slot(item)] == item.ID) {
			keep = append(keep, item)
		} else {
			drop = append(drop, item)
		}
	}
	return keep, drop
}

func (s *Store) drop(list []Checkpoint) error {
	var orders strings.Builder
	for _, item := range list {
		fmt.Fprintf(&orders, "delete %s\n", ref(item.ID))
	}
	if _, err := s.git.run(strings.NewReader(orders.String()), "update-ref", "--stdin"); err != nil {
		return err
	}
	s.git.cleanUp()
	_, err := s.git.run(nil, "prune", "--expire=now")
	return err
}

// removeOldStores deletes the checkpoints of other workspaces that had no new
// one for 30 days.
func removeOldStores(mine string) {
	stores, _ := filepath.Glob(filepath.Join(config.Dir(), "checkpoints", "*"))
	for _, dir := range stores {
		info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(refDir)))
		if dir == mine || err != nil || time.Since(info.ModTime()) < keepFor {
			continue
		}
		lock, err := sharedfile.Open(filepath.Join(dir, "lock"), os.O_RDWR, 0)
		if err != nil {
			continue
		}
		if tryLock(lock) {
			_ = os.RemoveAll(dir)
		}
		_ = lock.Close()
	}
}

func size(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, item fs.DirEntry, err error) error {
		if err != nil || item.IsDir() {
			return nil
		}
		if info, err := item.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}
