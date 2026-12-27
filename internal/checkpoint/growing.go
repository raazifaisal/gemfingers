package checkpoint

import (
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gemfingers/internal/pathid"
	"gemfingers/internal/secretfile"
)

// A checkpoint holds whole files. So a log of 900 KB that gets one line before each
// command would cost 900 KB each time. Such a file waits: the checkpoint keeps its
// older version, which is the beginning of the new one, and only the last lines are
// missing for some minutes. Before a tool or a command that can change more in the
// file than add to its end, the checkpoint takes all of it: see Whole and WholeFor.
// Until then the file is in the list of what was left out.
//
// The brake goes by time alone. The number of checkpoints in between, or one in which
// the file did not change, says nothing about how much is written in an hour.

const (
	growsFree  = 5 // So many versions are saved at once, and then one in growsEvery.
	growsEvery = 10 * time.Minute
	growsPart  = 8 // A file that grew by an eighth is saved in any case.

	// sourceSize is more than a source file has that somebody writes. A smaller file
	// only waits when its name is that of a log or of data, because Gemini can write a
	// program in many steps, and each step must come back.
	sourceSize = 256 << 10
)

// growth is how many versions of a file may be saved now.
type growth struct {
	free float64
	at   time.Time
}

func (g growth) refill(now time.Time) growth {
	return growth{min(growsFree, g.free+float64(now.Sub(g.at))/float64(growsEvery)), now}
}

// growing reports whether save keeps the older version of a file for now. It counts
// each call for a file that only grew, so save calls it once for a new content.
func (s *Store) growing(name string, old, e entry, data []byte) bool {
	switch size := old.length; {
	case size < looseSize || int64(len(data)) <= size || size < sourceSize && !isLog(name),
		old.mode != modeFile || e.mode != modeFile || old.rights != e.rights || old.extra || e.extra,
		secretfile.FormatOf(name) != secretfile.None,
		s.inWhole(filepath.Join(s.workspace, filepath.FromSlash(name))),
		blobID(data[:size]) != old.id:
		return false
	}
	now := time.Now()
	if s.clock != nil {
		now = s.clock()
	}
	g, known := s.growths[name]
	if !known {
		g = growth{growsFree, now}
		maps.DeleteFunc(s.growths, func(_ string, g growth) bool { return g.refill(now).free >= growsFree })
		if s.growths == nil {
			s.growths = map[string]growth{}
		}
	}
	g = g.refill(now)
	wait := g.free < 1 && (int64(len(data))-old.length)*growsPart < old.length
	if !wait {
		g.free = max(0, g.free-1)
	}
	s.growths[name] = g
	return wait
}

// isLog goes by the name: a log or a list of data that programs add lines to.
func isLog(name string) bool {
	base := strings.ToLower(path.Base(name))
	return strings.Contains(base, ".log") || // Also app.log.1.
		slices.Contains([]string{".out", ".csv", ".tsv", ".jsonl", ".ndjson", ".trace"}, path.Ext(base))
}

// Whole makes each save take all of one file until the caller calls the result. A
// file tool needs that: its change can be anywhere in the file, and the state right
// before it must come back.
func (s *Store) Whole(file string) (end func()) {
	file = pathid.Canonical(file)
	return s.WholeFor(func(other string) bool { return pathid.MaybeSame(file, other) }) // The disk of a Mac takes App.log for app.log.
}

// WholeFor is Whole for all files that reaches reports. It gets absolute paths.
func (s *Store) WholeFor(reaches func(file string) bool) (end func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.whole = append(s.whole, &reaches)
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.whole = slices.DeleteFunc(s.whole, func(other *func(string) bool) bool { return other == &reaches })
	}
}

func (s *Store) inWhole(file string) bool {
	return slices.ContainsFunc(s.whole, func(reaches *func(string) bool) bool { return (*reaches)(file) })
}
