package runtime

import (
	"bytes"
	"encoding/json"
	"os"
	"time"
)

// ClientCall is one call of a client from the call log.
type ClientCall struct {
	Tool       string
	Failed     bool
	Start, End time.Time
	Bytes      int
}

// ClientCalls reads the calls since a time from the call log and the full one
// before it. logging is false when the log is switched off.
func (rt *Runtime) ClientCalls(since time.Time) (calls []ClientCall, logging bool) {
	path := rt.AuditLog()
	if path == "" {
		return nil, false
	}
	rt.auditFileMu.Lock() // The file must not get its new name between the two.
	before, now := readLog(path+".1"), readLog(path)
	rt.auditFileMu.Unlock()
	return clientCalls(since, before, now), true
}

// ReadCalls is ClientCalls for another program than the server. The log can get
// its new name between the two reads. Then the next read has the missing rows.
func ReadCalls(path string, since time.Time) []ClientCall {
	return clientCalls(since, readLog(path+".1"), readLog(path))
}

// AuditLog is the path of the call log, or empty when it is switched off.
func (rt *Runtime) AuditLog() string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.auditPath
}

func clientCalls(since time.Time, logs ...[]byte) (calls []ClientCall) {
	for _, text := range logs {
		for line := range bytes.Lines(text) {
			// Inside of a string, the quotes have a backslash. So this is the field.
			if !bytes.Contains(line, []byte(`"ms":`)) {
				continue
			}
			var row struct {
				TS      time.Time `json:"ts"`
				Tool    string    `json:"tool"`
				IsError bool      `json:"isError"`
				MS      *float64  `json:"ms"`
				Bytes   *int      `json:"bytes"`
			}
			if json.Unmarshal(line, &row) != nil || row.MS == nil || row.Bytes == nil || row.TS.Before(since) {
				continue
			}
			took := time.Duration(*row.MS * float64(time.Millisecond))
			calls = append(calls, ClientCall{Tool: row.Tool, Failed: row.IsError, Start: row.TS.Add(-took), End: row.TS, Bytes: *row.Bytes})
		}
	}
	return calls
}

// readLog returns nothing for a log that is no normal file. A read of a terminal or
// a pipe can wait for ever, and every call that writes a row would wait with it.
func readLog(path string) []byte {
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return nil
	}
	text, _ := os.ReadFile(path)
	return text
}
