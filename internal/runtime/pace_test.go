package runtime

import (
	"testing"
	"time"
)

// Times are in milliseconds. A call without an end runs until all others are done.
func TestTheFasterWayIsNamedOnce(t *testing.T) {
	type call struct {
		read       bool
		start, end int
		failed     bool
	}
	read := func(start, end int) call { return call{read: true, start: start, end: end} }
	for name, c := range map[string]struct {
		calls []call
		want  int // the number of the call whose answer has the advice, or 0
	}{
		"three in a row":            {[]call{read(0, 5), read(2000, 2005), read(4000, 4005), read(6000, 6005), read(8000, 8005), read(10000, 10005)}, 3},
		"two in a row":              {[]call{read(0, 5), read(2000, 2005)}, 0},
		"all in one step":           {[]call{read(0, 5), read(10, 15), read(20, 25), read(30, 35), read(40, 45)}, 0},
		"exactly one second":        {[]call{read(0, 5), read(1005, 1010), read(2010, 2015), read(3015, 3020)}, 0},
		"the pause is after an end": {[]call{read(0, 3000), read(3500, 7000), read(7500, 9000), read(9500, 9600)}, 0},
		"something else between":    {[]call{read(0, 5), read(2000, 2005), {start: 4000, end: 4005}, read(6000, 6005), read(8000, 8005)}, 0},
		"after something else":      {[]call{{start: 0, end: 5}, read(2000, 2005), read(4000, 4005), read(6000, 6005)}, 4},
		"an error waits":            {[]call{read(0, 5), read(2000, 2005), {read: true, start: 4000, end: 4005, failed: true}, read(6000, 6005)}, 4},
		"the third overlaps":        {[]call{read(0, 5), read(2000, 2005), read(4000, 4500), read(4100, 4600), read(6000, 6005), read(8000, 8005)}, 0},
		"a command runs besides":    {[]call{{start: 0, end: 60000}, read(2000, 2005), read(4000, 4005), read(6000, 6005)}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			var p pace
			zero, got := wallClock(), 0
			for ms := 0; ms <= 60000; ms += 5 {
				now := zero.Add(time.Duration(ms) * time.Millisecond)
				for i, one := range c.calls {
					if one.end == ms && p.end(!one.failed, now) != "" {
						if got != 0 {
							t.Errorf("a second advice at call %d", i+1)
						}
						got = i + 1
					}
				}
				for _, one := range c.calls {
					if one.start == ms {
						p.start(one.read, now)
					}
				}
			}
			if got != c.want || p.open != 0 {
				t.Errorf("advice at call %d, want %d; %d calls open", got, c.want, p.open)
			}
		})
	}
}

func TestANewChatCanGetTheAdviceAgain(t *testing.T) {
	var p pace
	now := wallClock()
	three := func(pause time.Duration) (advice string) {
		for range readsInARow {
			now = now.Add(pause)
			p.start(true, now)
			advice += p.end(true, now)
		}
		return advice
	}
	if three(2*time.Second) != fasterWay || three(2*time.Second) != "" {
		t.Error("the advice must come once")
	}
	now = now.Add(sessionIdle)
	if three(2*time.Second) != fasterWay {
		t.Error("no advice after the idle limit")
	}
}
