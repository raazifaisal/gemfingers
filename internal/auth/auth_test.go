package auth

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMatchRefusesAnEmptyExpectedSecret(t *testing.T) {
	if Match("", "") {
		t.Fatal("an empty password was accepted because no password was set")
	}
	if !Match("secret", "secret") || Match("secret", "other") || Match("", "secret") {
		t.Fatal("Match gives a wrong answer")
	}
}

func TestLimiterIsSharedAndRefills(t *testing.T) {
	l := NewLimiter(5, 20*time.Millisecond)
	var passed atomic.Int32
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if l.Take() {
				passed.Add(1)
			}
		})
	}
	wg.Wait()
	if n := passed.Load(); n < 5 || n > 7 {
		t.Fatalf("50 requests at once: %d passed, want about 5", n)
	}
	time.Sleep(30 * time.Millisecond)
	if !l.Take() {
		t.Fatal("the budget did not fill again")
	}
	for l.Take() {
	}
	l.Return()
	if !l.Take() {
		t.Fatal("Return did not give the request back")
	}
}
