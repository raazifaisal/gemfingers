package codemode

import (
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"time"
)

// Limits that hold inside a worker. A script that runs away ends with a message
// and does not take the memory of the whole Mac. The memory limits are checked
// every few milliseconds, so a script can pass them for a moment.
const (
	maxTotalMemory = 768 << 20                   // all running scripts together
	workerMemory   = maxTotalMemory / maxRunning // one script: 128 MB
	maxDepth       = 1000                        // nested calls, and nesting of data
	maxIntBits     = 1 << 20                     // about 315,000 digits
	maxMessage     = 8 << 20                     // one message to the server
)

var memoryStats = []metrics.Sample{
	{Name: "/memory/classes/total:bytes"},
	{Name: "/memory/classes/heap/released:bytes"},
}

// usedMemory is what this process holds from the system, garbage included.
func usedMemory() int {
	s := append([]metrics.Sample(nil), memoryStats...)
	metrics.Read(s)
	return int(s[0].Value.Uint64() - s[1].Value.Uint64())
}

// limitWorker stops this process with an error message when the script holds too
// much memory. The Go runtime collects garbage harder before that point.
func limitWorker() {
	runtime.GOMAXPROCS(2)
	debug.SetMemoryLimit(workerMemory * 7 / 8)
	go func() {
		for range time.Tick(5 * time.Millisecond) {
			if usedMemory() > workerMemory {
				_ = send(map[string]any{"type": "error", "error": fmt.Sprintf(
					"MemoryError: the script held more than %d MB and was stopped. Handle the data in smaller parts and keep only what you need.", workerMemory>>20)})
				os.Exit(1)
			}
		}
	}()
}

// room raises MemoryError before a single step allocates count*size bytes that
// do not fit. The watchdog in limitWorker only sees memory that is already used.
func room(count, size int) error {
	if count <= 0 || size <= 0 || (count < 1<<20/size) {
		return nil
	}
	if count <= workerMemory/size {
		need := count * size
		if usedMemory()+need <= workerMemory {
			return nil
		}
		runtime.GC()
		debug.FreeOSMemory()
		if usedMemory()+need <= workerMemory {
			return nil
		}
	}
	return py("MemoryError", "this step does not fit in the %d MB of a script; work on smaller parts", workerMemory>>20)
}

// tooDeep guards every function that walks nested data.
func tooDeep(depth int) error {
	if depth <= maxDepth {
		return nil
	}
	return py("RecursionError", "maximum recursion depth exceeded: the data is nested more than %d levels deep", maxDepth)
}
