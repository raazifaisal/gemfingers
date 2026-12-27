package codemode

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gemfingers/internal/runtime"
	"gemfingers/internal/toolerr"
)

// Invoke runs a tool for the worker. It is injected so this package does not import tools.
type Invoke func(sessionID, name string, args map[string]any) (Reply, error)

// Reply is what a script gets from a tool.
type Reply struct {
	Text  string
	Plain *string // The text of a file as it is. nil for everything else.
}

const (
	maxCalls           = 64
	maxMemOps          = 256
	maxConcurrentCalls = 8
	maxRunning         = 6
	maxSeconds         = 120
	maxDoneExecutions  = 32
	maxLogs            = 200
	maxLogChars        = 2000
	maxLogTotalBytes   = 8 * 1024
	maxResultBytes     = 24 * 1024
	maxErrorBytes      = 4 * 1024
	maxStderrBytes     = 4096
	workerFlag         = "--gemfingers-code-worker"
)

// WorkerFlag is the argv switch for the isolated worker process.
func WorkerFlag() string { return workerFlag }

// IsWorker reports whether this process is the isolated worker.
func IsWorker(args []string) bool { return len(args) > 0 && args[0] == workerFlag }

// Manager tracks execute snippets for one server.
type Manager struct {
	mu       sync.Mutex
	items    map[string]*execution
	starting int
	seq      uint64
	timeout  time.Duration
}

// NewManager returns an empty execution table.
func NewManager() *Manager {
	return &Manager{
		items:   map[string]*execution{},
		timeout: maxSeconds * time.Second,
	}
}

type execution struct {
	id, session, scope string
	seq                uint64

	mu            sync.Mutex
	status        string
	result        any
	resultCut     bool
	errText       string
	logs          []string
	logBytes      int
	logsTruncated bool // No more lines are kept.
	lineCut       bool // At least one line lost its end.
	calls         int
	memOps        int
	later         bool // Its result did not come with the first answer.
	done          chan struct{}
	cmd           *exec.Cmd
	once          sync.Once
}

// Start validates code, launches the worker, and waits up to yieldMs.
func (m *Manager) Start(rt *runtime.Runtime, sessionID, code string, yieldMs int, invoke Invoke) (string, error) {
	return m.StartContext(context.Background(), rt, sessionID, code, yieldMs, invoke)
}

// StartContext validates code, launches the worker, and waits up to yieldMs or until ctx is canceled.
func (m *Manager) StartContext(ctx context.Context, rt *runtime.Runtime, sessionID, code string, yieldMs int, invoke Invoke) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(code) == "" {
		return "", toolerr.New("execute requires code")
	}
	scope := scopeFor(rt, sessionID)
	m.mu.Lock()
	m.pruneFinishedLocked()
	running := 0
	for _, item := range m.items {
		select {
		case <-item.done:
		default: // A killed worker holds its memory until it is gone.
			running++
		}
	}
	if running+m.starting >= maxRunning {
		m.mu.Unlock()
		return "", toolerr.Newf("Already running %d scripts. Call manage_task with Action \"list\", and then with \"status\" or \"kill\" for one of them.", maxRunning)
	}
	id := newID()
	if err := Validate(code); err != nil {
		m.seq++
		m.items[id] = &execution{id: id, session: sessionID, scope: scope, seq: m.seq, status: "failed", errText: err.Error(), done: closed()}
		m.mu.Unlock()
		return snapshot(id, "failed", false, nil, false, err.Error(), nil, false), nil
	}
	m.starting++
	m.mu.Unlock()

	releaseStarting := func() {
		m.mu.Lock()
		m.starting--
		m.mu.Unlock()
	}

	exe, err := os.Executable()
	if err != nil {
		releaseStarting()
		return "", err
	}
	cmd := exec.Command(exe, workerFlag)
	cmd.Env = workerEnv()
	setWorkerAttr(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		releaseStarting()
		return "", err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		releaseStarting()
		return "", err
	}
	stderrBuf := newCappedBuffer(maxStderrBytes)
	cmd.Stderr = stderrBuf
	if err := cmd.Start(); err != nil {
		releaseStarting()
		return "", err
	}

	m.mu.Lock()
	m.starting--
	m.seq++
	item := &execution{
		id:      id,
		session: sessionID,
		scope:   scope,
		seq:     m.seq,
		status:  "running",
		done:    make(chan struct{}),
		cmd:     cmd,
	}
	m.items[id] = item
	timeout := m.timeout
	if timeout <= 0 {
		timeout = maxSeconds * time.Second
	}
	m.mu.Unlock()

	toolTimeoutMs := 60_000
	if rt != nil && rt.HoldMs+15_000 > toolTimeoutMs {
		toolTimeoutMs = rt.HoldMs + 15_000
	}
	skipConfirm := rt != nil && (rt.SandboxActive() || rt.Yolo())
	go m.pump(rt, item, code, timeout, toolTimeoutMs, skipConfirm, stdin, stdout, stderrBuf, invoke)
	if rt != nil {
		if err := rt.Gone(ctx); err != nil { // Just now, and CloseScope did not find it in the list.
			_, _ = m.CancelFor(rt, sessionID, id)
			return "", err
		}
	}
	return waitSnapCtx(ctx, item, yieldMs)
}

// Poll waits on an execution that belongs to the session.
func (m *Manager) Poll(sessionID, id string, yieldMs int) (string, error) {
	return m.PollContext(context.Background(), sessionID, id, yieldMs)
}

// PollContext waits on an execution that belongs to the session, respecting ctx cancellation.
func (m *Manager) PollContext(ctx context.Context, sessionID, id string, yieldMs int) (string, error) {
	return m.PollContextFor(ctx, nil, sessionID, id, yieldMs)
}

// PollContextFor waits on an execution that belongs to sessionID or its OAuth claim scope.
func (m *Manager) PollContextFor(ctx context.Context, rt *runtime.Runtime, sessionID, id string, yieldMs int) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	item, err := m.getFor(rt, sessionID, id)
	if err != nil {
		return "", err
	}
	return waitSnapCtx(ctx, item, yieldMs)
}

// Cancel kills a running execution.
func (m *Manager) Cancel(sessionID, id string) (string, error) {
	return m.CancelFor(nil, sessionID, id)
}

// CancelFor kills a running execution belonging to sessionID or its OAuth claim scope.
func (m *Manager) CancelFor(rt *runtime.Runtime, sessionID, id string) (string, error) {
	item, err := m.getFor(rt, sessionID, id)
	if err != nil {
		return "", err
	}
	item.mu.Lock()
	var cmd *exec.Cmd
	if item.status == "running" {
		item.status = "cancelled"
		cmd = item.cmd
	}
	item.mu.Unlock()
	if cmd != nil {
		killWorker(cmd)
	}
	return waitSnap(item, 500), nil
}

// CloseAll stops every running Code Mode worker and waits briefly for them to be reaped.
func (m *Manager) CloseAll() int { return m.CloseScope("") }

// CloseScope does the same for the workers of one client ("client:<id>"). An
// empty scope means all.
func (m *Manager) CloseScope(scope string) int {
	m.mu.Lock()
	items := make([]*execution, 0, len(m.items))
	for _, item := range m.items {
		if scope == "" || item.scope == scope {
			items = append(items, item)
		}
	}
	m.mu.Unlock()

	var dones []chan struct{}
	killed := 0
	for _, item := range items {
		item.mu.Lock()
		var cmd *exec.Cmd
		if item.status == "running" {
			item.status = "cancelled"
			cmd = item.cmd
		}
		item.mu.Unlock()
		if cmd != nil {
			killWorker(cmd)
			killed++
			dones = append(dones, item.done)
		}
	}
	if len(dones) > 0 {
		deadline := time.NewTimer(2 * time.Second)
		defer deadline.Stop()
		for _, ch := range dones {
			select {
			case <-ch:
			case <-deadline.C:
				return killed
			}
		}
	}
	return killed
}

func scopeFor(rt *runtime.Runtime, sessionID string) string {
	if rt != nil {
		return rt.SessionScope(sessionID)
	}
	if sessionID == "" {
		sessionID = "stateless"
	}
	return "session:" + sessionID
}

func (m *Manager) get(sessionID, id string) (*execution, error) {
	return m.getFor(nil, sessionID, id)
}

func (m *Manager) getFor(rt *runtime.Runtime, sessionID, id string) (*execution, error) {
	scope := scopeFor(rt, sessionID)
	m.mu.Lock()
	defer m.mu.Unlock()
	item := m.items[id]
	if item == nil || !item.belongs(sessionID, scope) {
		return nil, toolerr.Newf("unknown execution %s", id)
	}
	return item, nil
}

func (m *Manager) pruneFinishedLocked() {
	var finished []*execution
	for _, item := range m.items {
		select {
		case <-item.done:
		default:
			continue
		}
		item.mu.Lock()
		running := item.status == "running"
		item.mu.Unlock()
		if !running {
			finished = append(finished, item)
		}
	}
	if len(finished) <= maxDoneExecutions {
		return
	}
	sort.Slice(finished, func(i, j int) bool {
		return finished[i].seq < finished[j].seq
	})
	drop := len(finished) - maxDoneExecutions
	for _, item := range finished[:drop] {
		delete(m.items, item.id)
	}
}

func (m *Manager) pump(
	rt *runtime.Runtime,
	item *execution,
	code string,
	timeout time.Duration,
	toolTimeoutMs int,
	skipConfirm bool,
	stdin io.WriteCloser,
	stdout io.Reader,
	stderrBuf *cappedBuffer,
	invoke Invoke,
) {
	var waitOnce sync.Once
	waitCmd := func() {
		waitOnce.Do(func() {
			item.mu.Lock()
			cmd := item.cmd
			item.mu.Unlock()
			if cmd != nil {
				_ = cmd.Wait()
				item.mu.Lock()
				item.cmd = nil
				item.mu.Unlock()
			}
		})
	}
	var (
		encMu       sync.Mutex
		stdinClosed bool
		enc         = json.NewEncoder(stdin)
	)
	writeMsg := func(payload map[string]any) {
		encMu.Lock()
		defer encMu.Unlock()
		if stdinClosed {
			return
		}
		_ = enc.Encode(payload)
	}
	closeStdin := func() {
		encMu.Lock()
		if !stdinClosed {
			stdinClosed = true
			_ = stdin.Close()
		}
		encMu.Unlock()
	}

	pumpCtx, pumpCancel := context.WithCancel(context.Background())
	defer func() {
		pumpCancel()
		closeStdin()
		item.mu.Lock()
		stillRunning := item.status == "running"
		cmd := item.cmd
		item.mu.Unlock()
		if stillRunning && cmd != nil {
			killWorker(cmd)
		}
		waitCmd()
		item.once.Do(func() { close(item.done) })
	}()

	timer := time.AfterFunc(timeout, func() {
		item.mu.Lock()
		if item.status == "running" {
			item.status = "failed"
			item.errText = fmt.Sprintf("execution timed out after %gs", timeout.Seconds())
			cmd := item.cmd
			item.mu.Unlock()
			pumpCancel()
			killWorker(cmd)
			return
		}
		item.mu.Unlock()
	})
	defer timer.Stop()

	writeMsg(map[string]any{"type": "run", "code": code, "tool_timeout_ms": toolTimeoutMs})
	sem := make(chan struct{}, maxConcurrentCalls)
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 10*1024*1024)
	for sc.Scan() {
		var msg workerMessage
		if json.Unmarshal(sc.Bytes(), &msg) != nil {
			continue
		}
		switch msg.Type {
		case "log":
			item.mu.Lock()
			if !item.logsTruncated {
				if len(item.logs) >= maxLogs {
					item.logsTruncated = true
				} else {
					line := clipRunes(msg.Line, maxLogChars)
					item.lineCut = item.lineCut || line != msg.Line
					if item.logBytes+len(line) > maxLogTotalBytes {
						item.logsTruncated = true
						if len(item.logs) == 0 {
							remain := maxLogTotalBytes - len("…")
							trimmed := trimUTF8Bytes(line, remain) + "…"
							item.logs = append(item.logs, trimmed)
							item.logBytes += len(trimmed)
						}
					} else {
						item.logs = append(item.logs, line)
						item.logBytes += len(line)
					}
				}
			}
			item.mu.Unlock()
		case "call":
			go func() {
				select {
				case sem <- struct{}{}:
				case <-pumpCtx.Done():
					return
				}
				defer func() { <-sem }()
				reply := invokeTool(item, msg.Name, msg.Args, skipConfirm, invoke)
				reply["id"] = msg.ID
				writeMsg(reply)
				if fatal, _ := reply["fatal"].(bool); fatal {
					var cmd *exec.Cmd
					item.mu.Lock()
					if item.status == "running" {
						item.status = "failed"
						item.errText, _ = reply["text"].(string)
						cmd = item.cmd
					}
					item.mu.Unlock()
					pumpCancel()
					if cmd != nil {
						killWorker(cmd)
					}
				}
			}()
		case "mem":
			reply := handleMemOp(rt, item, msg.Op, msg.Key, msg.Value)
			reply["id"] = msg.ID
			writeMsg(reply)
		case "done":
			result, cut := truncateResult(msg.Result, maxResultBytes)
			item.mu.Lock()
			item.result, item.resultCut = result, cut
			if item.status == "running" {
				item.status = "completed"
			}
			item.mu.Unlock()
			return
		case "error":
			item.mu.Lock()
			if item.status == "running" {
				item.status = "failed"
				item.errText = msg.Error
			}
			item.mu.Unlock()
			return
		}
	}
	scanErr := sc.Err()

	waitCmd()
	item.mu.Lock()
	if item.status == "running" {
		item.status = "failed"
		detail := strings.TrimSpace(stderrBuf.String())
		if detail != "" {
			item.errText = detail
		} else if scanErr != nil {
			item.errText = scanErr.Error()
		} else {
			item.errText = "execute worker exited unexpectedly"
		}
	}
	item.mu.Unlock()
}

// workerMessage is one line from the worker. Args and Result stay JSON here,
// because decoding them into any would round ints above 2**53.
type workerMessage struct {
	Type   string          `json:"type"`
	ID     int64           `json:"id"`
	Line   string          `json:"line"`
	Error  string          `json:"error"`
	Name   string          `json:"name"`
	Args   json.RawMessage `json:"args"`
	Op     string          `json:"op"`
	Key    string          `json:"key"`
	Value  string          `json:"value"`
	Result json.RawMessage `json:"result"`
}

func invokeTool(item *execution, name string, args json.RawMessage, skipConfirm bool, invoke Invoke) map[string]any {
	var obj map[string]any
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	if dec.Decode(&obj) != nil || obj == nil {
		return map[string]any{"text": name + " arguments must be a dict", "isError": true}
	}
	if !skipConfirm && name == "run_command" {
		if v, exists := obj["Confirm"]; exists && v != nil && v != false {
			return map[string]any{"text": "Confirm=true is not allowed inside execute; call run_command directly after user confirmation.", "isError": true}
		}
	}
	item.mu.Lock()
	if item.status != "running" {
		item.mu.Unlock()
		return map[string]any{"text": "execution is no longer running", "isError": true}
	}
	item.calls++
	calls := item.calls
	session := item.session
	item.mu.Unlock()
	if calls > maxCalls {
		return map[string]any{"text": fmt.Sprintf("script exceeded %d tool calls", maxCalls), "isError": true, "fatal": true}
	}
	got, err := guarded(invoke)(session, name, obj)
	if err != nil {
		return map[string]any{"text": err.Error(), "isError": true}
	}
	reply := map[string]any{"text": got.Text, "isError": false}
	if got.Plain != nil {
		reply["plain"] = *got.Plain
	}
	return reply
}

// guarded is invoke, but a bug in one tool does not end the server.
func guarded(invoke Invoke) Invoke {
	return func(session, name string, args map[string]any) (reply Reply, err error) {
		defer toolerr.Caught(name, &err)
		return invoke(session, name, args)
	}
}

func handleMemOp(rt *runtime.Runtime, item *execution, op, key, rawJSON string) map[string]any {
	if rt == nil {
		return map[string]any{"error": "session memory unavailable"}
	}
	item.mu.Lock()
	item.memOps++
	ops := item.memOps
	session := item.session
	item.mu.Unlock()
	if ops > maxMemOps {
		return map[string]any{"error": fmt.Sprintf("script exceeded %d memory operations", maxMemOps)}
	}
	switch op {
	case "set":
		if _, err := rt.MemorySet(session, key, json.RawMessage(rawJSON)); err != nil {
			return map[string]any{"error": err.Error()}
		}
		return map[string]any{"found": true}
	case "get":
		raw, ok := rt.MemoryGet(session, key)
		if !ok {
			return map[string]any{"found": false}
		}
		return map[string]any{"found": true, "value": string(raw)}
	case "has":
		_, ok := rt.MemoryGet(session, key)
		return map[string]any{"found": ok}
	case "delete":
		ok := rt.MemoryDelete(session, key)
		return map[string]any{"found": ok}
	case "keys":
		metas := rt.MemoryList(session)
		keys := make([]string, len(metas))
		for i, meta := range metas {
			keys[i] = meta.Key
		}
		b, _ := json.Marshal(keys)
		return map[string]any{"found": true, "value": string(b)}
	case "clear":
		n := rt.MemoryClear(session)
		return map[string]any{"found": true, "value": fmt.Sprintf("%d", n)}
	default:
		return map[string]any{"error": fmt.Sprintf("unknown memory op %q", op)}
	}
}

func waitSnap(item *execution, yieldMs int) string {
	snap, _ := waitSnapCtx(context.Background(), item, yieldMs)
	return snap
}

func waitSnapCtx(ctx context.Context, item *execution, yieldMs int) (string, error) {
	if yieldMs < 1 {
		yieldMs = 1
	}
	timer := time.NewTimer(time.Duration(yieldMs) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-item.done:
	case <-ctx.Done(): // Nobody got this answer, so the script stays in the list.
		item.mu.Lock()
		item.later = true
		item.mu.Unlock()
		return "", ctx.Err()
	case <-timer.C:
	}
	item.mu.Lock()
	status := item.status
	item.later = item.later || status == "running"
	var result any
	resultCut := item.resultCut
	if status == "completed" {
		result = item.result
	}
	errText := item.errText
	logs := append([]string(nil), item.logs...)
	logsTruncated := item.logsTruncated || item.lineCut
	item.mu.Unlock()
	return snapshot(item.id, status, status == "running", result, resultCut, errText, logs, logsTruncated), nil
}

func snapshot(id, status string, running bool, result any, resultCut bool, errText string, logs []string, logsTruncated bool) string {
	if logs == nil {
		logs = []string{}
	}
	payload := map[string]any{"execution_id": id, "status": status, "running": running, "logs": logs}
	if logsTruncated {
		payload["logs_truncated"] = true
		payload["logs_note"] = "Part of the print output is missing: a line keeps 2,000 characters, and all lines together keep 200 lines and 8 KB. Return the text as the result (up to 24 KB) or print smaller parts."
	}
	if running {
		payload["next"] = "To wait for the result, call manage_task with Action \"status\" and this execution_id as TaskId."
	}
	if status == "completed" {
		payload["result"] = result
		if resultCut {
			payload["truncated"] = true
			payload["truncation_note"] = "Result exceeded 24 KB and was truncated. Filter or summarize inside execute, or write to a workspace file and read with read_file."
		}
	}
	if errText != "" {
		if len(errText) > maxErrorBytes {
			errText = trimUTF8Bytes(errText, maxErrorBytes-len("…")) + "…"
		}
		payload["error"] = errText
	}
	raw, _ := jsonLine(payload)
	return strings.TrimSuffix(string(raw), "\n")
}

// jsonLine is json.Marshal plus a line end. It leaves <, > and & as they are,
// because escaping them makes HTML and code up to six times longer.
func jsonLine(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(v)
	return buf.Bytes(), err
}

// truncateResult returns the JSON as it is, or a text preview when it is too long.
func truncateResult(result json.RawMessage, maxBytes int) (any, bool) {
	if len(result) <= maxBytes {
		return result, false
	}
	var text string
	if json.Unmarshal(result, &text) != nil {
		text = string(result)
	}
	budget := maxBytes - 4
	if budget < 0 {
		budget = 0
	}
	for {
		preview := trimUTF8Bytes(text, budget) + "…"
		enc, mErr := json.Marshal(preview)
		if (mErr == nil && len(enc) <= maxBytes) || budget == 0 {
			return preview, true
		}
		next := budget * maxBytes / len(enc)
		if next >= budget {
			next = budget - 16
		}
		if next < 0 {
			next = 0
		}
		budget = next
	}
}

func trimUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

func workerEnv() []string {
	env := []string{"PATH=" + os.Getenv("PATH")}
	for _, key := range []string{"SYSTEMROOT", "COMSPEC", "TEMP", "TMP"} {
		if val := os.Getenv(key); val != "" {
			env = append(env, key+"="+val)
		}
	}
	return env
}

func clipRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}

type cappedBuffer struct {
	mu    sync.Mutex
	limit int
	buf   bytes.Buffer
}

func newCappedBuffer(limit int) *cappedBuffer {
	return &cappedBuffer{limit: limit}
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if remain := b.limit - b.buf.Len(); remain > 0 {
		if len(p) <= remain {
			_, _ = b.buf.Write(p)
		} else {
			_, _ = b.buf.Write(p[:remain])
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func closed() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

func newID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return hex.EncodeToString(buf[:])
	}
	return strconvHex(time.Now().UnixNano())
}

func strconvHex(n int64) string {
	const digits = "0123456789abcdef"
	buf := make([]byte, 16)
	for i := 15; i >= 0; i-- {
		buf[i] = digits[n&0xf]
		n >>= 4
	}
	return string(buf)
}
