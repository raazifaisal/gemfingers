package checkpoint

import "time"

// ChangedSince counts the files that changed after each moment. It goes by the
// times on the disk, so it reads no file and stores nothing. A deleted file is
// not in the number, and neither is an ignored one.
func (s *Store) ChangedSince(moments ...time.Time) (counts []int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.off {
		return nil, ErrOff
	}
	counts = make([]int, len(moments))
	return counts, s.locked(func() error {
		root, err := s.openRoot()
		if err != nil {
			return err
		}
		defer root.Close()
		now, err := s.look(root, view{})
		if err != nil {
			return err
		}
		for _, e := range now.files {
			for i, moment := range moments {
				if !e.extra && e.stat.last().After(moment) {
					counts[i]++
				}
			}
		}
		return nil
	})
}
