package codemode

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"
)

var sendMu sync.Mutex

// RunWorker is the isolated subprocess. It has no access to the server's memory.
func RunWorker() {
	limitWorker()
	in := bufio.NewReader(os.Stdin)
	line, err := in.ReadBytes('\n')
	if err != nil {
		return
	}
	var init map[string]any
	if json.Unmarshal(line, &init) != nil {
		_ = send(map[string]any{"type": "error", "error": "worker did not receive a run request"})
		return
	}
	code, _ := init["code"].(string)
	toolTimeout := 65 * time.Second
	if raw, ok := init["tool_timeout_ms"].(float64); ok && raw > 0 {
		toolTimeout = time.Duration(raw) * time.Millisecond
	}
	var (
		pendingMu sync.Mutex
		pending   = map[int64]chan map[string]any{}
		next      int64
	)
	go func() {
		for {
			raw, err := in.ReadBytes('\n')
			if err != nil {
				// The server is gone or done with this script. The time limit is
				// in the server, so a script in an endless loop must end here.
				os.Exit(1)
			}
			var msg map[string]any
			if json.Unmarshal(raw, &msg) != nil {
				continue
			}
			idVal, ok := msg["id"].(float64)
			if !ok {
				continue
			}
			id := int64(idVal)
			pendingMu.Lock()
			ch := pending[id]
			delete(pending, id)
			pendingMu.Unlock()
			if ch != nil {
				ch <- msg
			}
		}
	}()
	sendRPC := func(payload map[string]any) (map[string]any, error) {
		pendingMu.Lock()
		next++
		id := next
		ch := make(chan map[string]any, 1)
		pending[id] = ch
		pendingMu.Unlock()

		payload["id"] = id
		if err := send(payload); err != nil {
			pendingMu.Lock()
			delete(pending, id)
			pendingMu.Unlock()
			return nil, err
		}

		timer := time.NewTimer(toolTimeout)
		defer timer.Stop()
		select {
		case msg := <-ch:
			return msg, nil
		case <-timer.C:
			pendingMu.Lock()
			delete(pending, id)
			pendingMu.Unlock()
			return nil, fmt.Errorf("tool call timed out")
		}
	}
	call := func(name string, args map[string]any) (map[string]any, error) {
		msg, err := sendRPC(map[string]any{"type": "call", "name": name, "args": args})
		if err != nil {
			return nil, err
		}
		if fatal, _ := msg["fatal"].(bool); fatal {
			return nil, fmt.Errorf("%v", msg["text"])
		}
		text, _ := msg["text"].(string)
		isErr, _ := msg["isError"].(bool)
		got := map[string]any{"text": text, "isError": isErr}
		if plain, ok := msg["plain"].(string); ok {
			got["plain"] = plain
		}
		return got, nil
	}
	mem := func(op, key, rawJSON string) (string, bool, error) {
		msg, err := sendRPC(map[string]any{"type": "mem", "op": op, "key": key, "value": rawJSON})
		if err != nil {
			return "", false, err
		}
		if errText, _ := msg["error"].(string); errText != "" {
			return "", false, fmt.Errorf("%s", errText)
		}
		val, _ := msg["value"].(string)
		found, _ := msg["found"].(bool)
		return val, found, nil
	}
	log := func(line string) {
		_ = send(map[string]any{"type": "log", "line": clipRunes(line, maxLogChars+1)})
	}
	result, err := execJSON(code, host{call: call, mem: mem, log: log})
	if err == nil {
		err = send(map[string]any{"type": "done", "result": json.RawMessage(result)})
	}
	if err != nil {
		_ = send(map[string]any{"type": "error", "error": clipRunes(err.Error(), maxErrorBytes)})
	}
}

// send writes one message as a line. The server reads lines up to 10 MB.
func send(payload map[string]any) error {
	raw, err := jsonLine(payload)
	if err != nil {
		return err
	}
	if len(raw) > maxMessage {
		return py("ValueError", "the data is larger than %d MB, the limit between a script and the server; send or return it in parts", maxMessage>>20)
	}
	sendMu.Lock()
	defer sendMu.Unlock()
	_, err = os.Stdout.Write(raw)
	return err
}
