package runtime

import "time"

// Gemini needs seconds for a step, and this server needs milliseconds for a call.
// So the slowest way to look at a project is one read after another, and after
// three of them the answer names the faster way.
const (
	readsInARow = 3
	stepPause   = time.Second // Calls of one step follow each other faster.
	fasterWay   = "[GemFingers] These reads came one by one, and each step costs seconds while a call costs milliseconds. Send independent reads and searches in ONE step: several calls at once, read_file with Paths, or one execute script with gather."
)

// pace belongs to a client and not to a session: Gemini spreads the calls of one
// chat over several sessions, and none of them sees all reads or an overlap. One
// count for the whole server would mix the chats of two clients.
type pace struct {
	open   int       // calls that run now
	alone  int       // single reads in a row, each one after a pause
	answer time.Time // when the last call ended
	told   bool
}

func (p *pace) start(read bool, now time.Time) {
	pause := now.Sub(p.answer)
	if p.open == 0 && pause > sessionIdle {
		*p = pace{} // By now every session is forgotten, so this is a new chat.
	}
	if read && p.open == 0 && pause > stepPause {
		p.alone++
	} else {
		p.alone = 0
	}
	p.open++
}

// end returns the advice, once. A call that began in the meantime has set alone
// to 0. An answer with an error leaves the advice to the next read.
func (p *pace) end(ok bool, now time.Time) string {
	p.open--
	p.answer = now
	if !ok || p.told || p.alone < readsInARow {
		return ""
	}
	p.told = true
	return fasterWay
}

// StartCall notes that a tool call begins. read is true for a call that only looks
// at one thing. The caller must call end when the answer is ready, and adds the
// advice to it.
func (rt *Runtime) StartCall(sessionID string, read bool) (end func(ok bool) (advice string)) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	owner, _ := rt.scopeKeyLocked(sessionID)
	c := rt.clientLocked(owner)
	c.pace.start(read, wallClock())
	return func(ok bool) string {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		return c.pace.end(ok, wallClock())
	}
}
