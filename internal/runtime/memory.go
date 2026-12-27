package runtime

import (
	"encoding/json"
	"sort"
	"strings"

	"gemfingers/internal/toolerr"
)

const (
	maxMemoryKeys       = 64
	maxMemoryKeyLen     = 128
	maxMemoryValueBytes = 256 * 1024
	maxMemoryTotalBytes = 2 * 1024 * 1024
)

// MemoryEntry is one cached scratchpad entry inside a session scope.
type MemoryEntry struct {
	Key       string
	Data      json.RawMessage
	Bytes     int
	UpdatedAt string
}

// MemoryMeta describes a stored scratchpad entry without its payload.
type MemoryMeta struct {
	Key       string `json:"key"`
	Bytes     int    `json:"bytes"`
	UpdatedAt string `json:"updated_at"`
}

// MemorySummary summarizes one scope's in-memory scratchpad for the audit UI.
type MemorySummary struct {
	SessionID  string
	Keys       int
	TotalBytes int
	UpdatedAt  string
}

func validateMemoryKey(key string) (string, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return "", toolerr.New("Key is required")
	}
	if len(key) > maxMemoryKeyLen {
		return "", toolerr.Newf("Key exceeds %d bytes", maxMemoryKeyLen)
	}
	return key, nil
}

func (rt *Runtime) scopeKeyLocked(sessionID string) (string, *Session) {
	if sessionID == "" {
		sessionID = "stateless"
	}
	if s := rt.sessions[sessionID]; s != nil {
		return s.ClaimOwner(), s
	}
	return "session:" + sessionID, nil
}

func displayScope(owner string) string {
	return strings.TrimPrefix(owner, "session:")
}

// MemorySet stores a JSON payload under key for the session's claim scope.
func (rt *Runtime) MemorySet(sessionID, key string, raw json.RawMessage) (int, error) {
	if rt == nil {
		return 0, toolerr.New("runtime unavailable")
	}
	cleanKey, err := validateMemoryKey(key)
	if err != nil {
		return 0, err
	}
	if !json.Valid(raw) {
		return 0, toolerr.New("memory value must be valid JSON")
	}
	if len(raw) > maxMemoryValueBytes {
		return 0, toolerr.Newf("memory value for %q exceeds %d KB limit", cleanKey, maxMemoryValueBytes/1024)
	}
	_ = rt.Session(sessionID)
	now := wallClock()
	stamp := now.Format("15:04:05")

	rt.mu.Lock()
	defer rt.mu.Unlock()
	scope, s := rt.scopeKeyLocked(sessionID)
	bucket := rt.clientLocked(scope).memory
	existing, existed := bucket[cleanKey]
	if !existed && len(bucket) >= maxMemoryKeys {
		return 0, toolerr.Newf("session memory reached limit of %d keys; delete or clear unused keys first", maxMemoryKeys)
	}
	total := 0
	for _, entry := range bucket {
		total += entry.Bytes
	}
	if existed {
		total -= existing.Bytes
	}
	if total+len(raw) > maxMemoryTotalBytes {
		return 0, toolerr.Newf("session memory exceeds %d KB total budget; delete or clear unused keys first", maxMemoryTotalBytes/1024)
	}
	cp := append(json.RawMessage(nil), raw...)
	bucket[cleanKey] = MemoryEntry{
		Key:       cleanKey,
		Data:      cp,
		Bytes:     len(cp),
		UpdatedAt: stamp,
	}
	if s != nil {
		s.lastSeen = now
	}
	return len(cp), nil
}

// MemoryGet returns the stored JSON payload for key in sessionID's claim scope.
func (rt *Runtime) MemoryGet(sessionID, key string) (json.RawMessage, bool) {
	if rt == nil {
		return nil, false
	}
	cleanKey := strings.TrimSpace(key)
	if cleanKey == "" {
		return nil, false
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	scope, s := rt.scopeKeyLocked(sessionID)
	entry, ok := rt.clientLocked(scope).memory[cleanKey]
	if !ok {
		return nil, false
	}
	if s != nil {
		s.lastSeen = wallClock()
	}
	return append(json.RawMessage(nil), entry.Data...), true
}

// MemoryDelete removes key from sessionID's claim scope and reports whether it existed.
func (rt *Runtime) MemoryDelete(sessionID, key string) bool {
	if rt == nil {
		return false
	}
	cleanKey := strings.TrimSpace(key)
	if cleanKey == "" {
		return false
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	scope, s := rt.scopeKeyLocked(sessionID)
	bucket := rt.clientLocked(scope).memory
	if _, ok := bucket[cleanKey]; !ok {
		return false
	}
	delete(bucket, cleanKey)
	if s != nil {
		s.lastSeen = wallClock()
	}
	return true
}

// MemoryList returns metadata for all keys stored in sessionID's claim scope.
func (rt *Runtime) MemoryList(sessionID string) []MemoryMeta {
	if rt == nil {
		return nil
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	scope, _ := rt.scopeKeyLocked(sessionID)
	bucket := rt.clientLocked(scope).memory
	if len(bucket) == 0 {
		return nil
	}
	out := make([]MemoryMeta, 0, len(bucket))
	for _, entry := range bucket {
		out = append(out, MemoryMeta{
			Key:       entry.Key,
			Bytes:     entry.Bytes,
			UpdatedAt: entry.UpdatedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// MemoryClear deletes every memory entry in sessionID's claim scope and returns how many were removed.
func (rt *Runtime) MemoryClear(sessionID string) int {
	if rt == nil {
		return 0
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	scope, s := rt.scopeKeyLocked(sessionID)
	bucket := rt.clientLocked(scope).memory
	n := len(bucket)
	clear(bucket)
	if s != nil {
		s.lastSeen = wallClock()
	}
	return n
}

// ActiveMemorySummaries returns summaries for every scope that currently holds memory entries.
func (rt *Runtime) ActiveMemorySummaries() []MemorySummary {
	if rt == nil {
		return nil
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	var out []MemorySummary
	for scope, c := range rt.clients {
		bucket := c.memory
		if len(bucket) == 0 {
			continue
		}
		total := 0
		latest := ""
		for _, entry := range bucket {
			total += entry.Bytes
			if entry.UpdatedAt > latest {
				latest = entry.UpdatedAt
			}
		}
		out = append(out, MemorySummary{
			SessionID:  displayScope(scope),
			Keys:       len(bucket),
			TotalBytes: total,
			UpdatedAt:  latest,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SessionID < out[j].SessionID })
	return out
}
