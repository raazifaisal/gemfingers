package auth

import (
	"sync"
	"time"
)

// Limiter is one request budget for all senders together. It never looks at the
// sender, because behind a tunnel every sender has the same address and the
// headers that tell them apart can be forged. The budget fills again at a steady
// rate, so a flood blocks others only while it runs and never for a fixed time.
type Limiter struct {
	mu    sync.Mutex
	burst float64
	every time.Duration
	left  float64
	last  time.Time
}

// NewLimiter allows burst requests at once and one more after each interval.
func NewLimiter(burst int, every time.Duration) *Limiter {
	return &Limiter{burst: float64(burst), every: every, left: float64(burst), last: time.Now()}
}

// Take uses one request of the budget. It reports false when none is left.
func (l *Limiter) Take() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	l.left = min(l.burst, l.left+float64(now.Sub(l.last))/float64(l.every))
	l.last = now
	if l.left < 1 {
		return false
	}
	l.left--
	return true
}

// Return gives back a request that turned out to be good.
func (l *Limiter) Return() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.left = min(l.burst, l.left+1)
}
