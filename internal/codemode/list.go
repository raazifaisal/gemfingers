package codemode

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"gemfingers/internal/runtime"
)

// belongs reports whether a session may see this script: it started it, or it is
// another session of the same OAuth client.
func (e *execution) belongs(sessionID, scope string) bool {
	return e.session == sessionID || e.scope != "" && e.scope == scope
}

// Has reports whether id is a script of this session or of its OAuth client.
func (m *Manager) Has(rt *runtime.Runtime, sessionID, id string) bool {
	_, err := m.getFor(rt, sessionID, id)
	return err == nil
}

// List has one row for each script that did not end within its first call. The
// others are left out, because their result was in the answer to that call.
func (m *Manager) List(rt *runtime.Runtime, sessionID string) []string {
	scope := scopeFor(rt, sessionID)
	m.mu.Lock()
	defer m.mu.Unlock()
	var found []*execution
	for _, item := range m.items {
		if item.belongs(sessionID, scope) {
			found = append(found, item)
		}
	}
	slices.SortFunc(found, func(a, b *execution) int { return cmp.Compare(a.seq, b.seq) })
	var rows []string
	for _, item := range found {
		item.mu.Lock()
		if item.later {
			rows = append(rows, fmt.Sprintf("%s %s script, %d tool calls", item.id, strings.ToUpper(item.status), item.calls))
		}
		item.mu.Unlock()
	}
	return rows
}
