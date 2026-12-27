package runtime

// EndSession is called when an MCP session has closed. The files that it claimed
// are free again. Tasks and memory stay until the idle limit, because an
// OAuth client opens a new session for each batch of calls.
func (rt *Runtime) EndSession(id string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if session := rt.sessions[id]; session != nil {
		clear(session.claims)
	}
}

// EndClient is called when the connection of an OAuth client has ended for good.
// Its commands stop, the owner is not asked for it any more, and the files that it
// claimed are free for the next client.
// An empty owner means every client.
func (rt *Runtime) EndClient(owner string) {
	rt.endCalls(owner)
	for _, task := range rt.allTasks() {
		if owner == "" || task.client.owner == owner {
			task.kill()
			task.full.drop()
		}
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for _, session := range rt.sessions {
		if owner == "" || session.ClaimOwner() == owner {
			clear(session.claims)
		}
	}
}
