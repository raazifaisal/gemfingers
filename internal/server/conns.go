package server

import (
	"context"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// limitConnections lets at most n connections be open. When all places are
// taken, the oldest connection without an accepted request makes room. Anybody
// who knows the public address can open connections that do nothing, and those
// must not keep Gemini and the owner out.
func limitConnections(ln net.Listener, n int) net.Listener {
	return &limitedListener{Listener: ln, places: make(chan struct{}, n), closed: make(chan struct{})}
}

type limitedListener struct {
	net.Listener
	places chan struct{}
	closed chan struct{}
	once   sync.Once

	mu   sync.Mutex
	open []*limitedConn // The oldest first.
}

// Close also ends an Accept that waits for a free place. Without this the server
// could not stop while the limit is reached.
func (l *limitedListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return l.Listener.Close()
}

func (l *limitedListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		return conn, nil
	}
	if !l.takePlace() {
		_ = conn.Close()
		return nil, net.ErrClosed
	}
	limited := &limitedConn{TCPConn: tcp}
	limited.release = sync.OnceFunc(func() {
		l.mu.Lock()
		l.open = slices.DeleteFunc(l.open, func(c *limitedConn) bool { return c == limited })
		l.mu.Unlock()
		<-l.places
	})
	l.mu.Lock()
	l.open = append(l.open, limited)
	l.mu.Unlock()
	return limited, nil
}

// takePlace is false when the server stops.
func (l *limitedListener) takePlace() bool {
	for {
		select {
		case l.places <- struct{}{}:
			return true
		default:
		}
		if l.closeOldest() {
			continue
		}
		select { // Every connection is in use.
		case <-l.closed:
			return false
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// closeOldest reports whether it found a connection that it could close.
func (l *limitedListener) closeOldest() bool {
	l.mu.Lock()
	i := slices.IndexFunc(l.open, func(c *limitedConn) bool { return !c.inUse.Load() })
	if i < 0 {
		l.mu.Unlock()
		return false
	}
	oldest := l.open[i]
	l.mu.Unlock()
	_ = oldest.Close()
	return true
}

type limitedConn struct {
	*net.TCPConn
	release func()
	inUse   atomic.Bool // It carries a request that was accepted.
}

func (c *limitedConn) Close() error {
	defer c.release()
	return c.TCPConn.Close()
}

type connKey struct{}

// withConn lets a request find its connection. See http.Server.ConnContext.
func withConn(ctx context.Context, conn net.Conn) context.Context {
	return context.WithValue(ctx, connKey{}, conn)
}

// openRequests are the accepted requests to /mcp that still run. They keep their
// connection, and they end when the owner ends the client: a stream could stay
// open for hours after its token is gone.
type openRequests struct {
	mu   sync.Mutex
	last int
	open map[string]openRequest // By the number that start gives.
}

type openRequest struct {
	owner  string
	ctx    context.Context
	cancel context.CancelFunc
}

// numberHeader takes the number of a request to its tool call. The MCP library
// gives a call the headers of its request, but not its context.
const numberHeader = "X-Gemfingers-Request"

// start returns the request to work with. The caller must call done at the end.
func (o *openRequests) start(r *http.Request, owner string) (request *http.Request, done func()) {
	ctx, cancel := context.WithCancel(r.Context())
	o.mu.Lock()
	if o.open == nil {
		o.open = map[string]openRequest{}
	}
	o.last++
	number := strconv.Itoa(o.last)
	o.open[number] = openRequest{owner, ctx, cancel}
	o.mu.Unlock()
	r.Header.Set(numberHeader, number) // Also over one that the client sent.
	conn, limited := ctx.Value(connKey{}).(*limitedConn)
	if limited {
		conn.inUse.Store(true)
	}
	return r.WithContext(ctx), func() {
		cancel()
		o.mu.Lock()
		delete(o.open, number)
		o.mu.Unlock()
		if limited {
			conn.inUse.Store(false)
		}
	}
}

// follow ends the context of a tool call with its HTTP request: when the client has
// closed the connection, nobody gets the answer. Without this, a command that waits
// for the owner would still run after his approval.
func (o *openRequests) follow(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if extra := req.GetExtra(); extra != nil && method == "tools/call" {
			o.mu.Lock()
			item, open := o.open[extra.Header.Get(numberHeader)]
			o.mu.Unlock()
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			defer cancel()
			if open {
				defer context.AfterFunc(item.ctx, cancel)()
			} else { // It has ended before the call began.
				cancel()
			}
		}
		return next(ctx, method, req)
	}
}

// end stops the requests of one client. An empty owner means all.
func (o *openRequests) end(owner string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, item := range o.open {
		if owner == "" || item.owner == owner {
			item.cancel()
		}
	}
}
