// Package server builds the stdio and local HTTP MCP entry points.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/auth"
	"gemfingers/internal/codemode"
	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
	"gemfingers/internal/jsontext"
	"gemfingers/internal/oauth"
	"gemfingers/internal/runtime"
	"gemfingers/internal/settings"
	"gemfingers/internal/toolerr"
	"gemfingers/internal/tools"
	"gemfingers/internal/touch"
	"gemfingers/internal/version"
	"gemfingers/internal/web"
)

const (
	// sessionTimeout closes an MCP session that got no request for this long. A
	// running call stops the clock.
	sessionTimeout = 2 * time.Hour
	// requestTime is the limit for reading one request, headers and body. It does
	// not limit the answer: a tool call may run longer and a stream may stay open.
	requestTime = 30 * time.Second
	headerTime  = 10 * time.Second
	// idleTime is longer than the 90 seconds for which cloudflared keeps an idle
	// connection, so that the server does not close one that is about to be used.
	idleTime       = 2 * time.Minute
	maxConnections = 200
	maxHeaderBytes = 64 << 10
)

// New builds an MCP server for this runtime. The other arguments described the
// connection for a tool that was removed.
func New(rt *runtime.Runtime, _ bool, _ string, _ int) *mcp.Server {
	mgr := codemode.NewManager()
	if rt != nil {
		rt.OnClose(func() { mgr.CloseAll() })
	}
	return newServerWithManager(rt, mgr, tools.InstructionsFor(rt))
}

func newServerWithManager(rt *runtime.Runtime, mgr *codemode.Manager, instr string) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{
		Name:        "gemfingers",
		Title:       "GemFingers",
		Description: "Primary local project workspace MCP server. Prefer these tools to read, search, edit files, and run builds, tests, or git commands directly inside the owner's configured project directory instead of using isolated scratch environments or only printing code snippets. Call workspace_context first when connecting in a session to load the live AGENTS.md/CLAUDE.md rules and up-to-date skills index instead of relying on cached descriptions.",
		Version:     version.Version,
		Icons: []mcp.Icon{{
			Source:   web.SVGDataURI(),
			MIMEType: "image/svg+xml",
			Sizes:    []string{"any"},
		}},
	}, &mcp.ServerOptions{
		Instructions: instr,
		Capabilities: &mcp.ServerCapabilities{
			Tools: &mcp.ToolCapabilities{ListChanged: false},
		},
	})
	tools.Mount(server, rt, mgr)
	tools.MountCode(server, rt, mgr)
	tools.MountChatPanel(server, rt)
	server.AddReceivingMiddleware(surviveBugs)
	server.AddReceivingMiddleware(hideValues(rt))
	return server
}

// surviveBugs answers a tool call that hits a bug, and the server goes on. The
// MCP library runs each call in a goroutine of its own, so net/http cannot do it.
func surviveBugs(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (result mcp.Result, err error) {
		call, ok := req.GetParams().(*mcp.CallToolParamsRaw)
		if !ok {
			return next(ctx, method, req)
		}
		var bug error
		defer func() {
			if bug != nil {
				result, err = &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: bug.Error()}}}, nil
			}
		}()
		defer toolerr.Caught(call.Name, &bug)
		return next(ctx, method, req)
	}
}

// Handler serves /mcp and /healthz. The MCP handler is local and has no OAuth.
// Options configures the HTTP server. Connect local skips OAuth.
type Options struct {
	Connect    string
	PublicBase string
	ListenHost string
	ListenPort int
	OwnerToken string
	Workspace  string
	// BearerToken lets its holder in without the login. The command line refuses
	// it in the remote modes unless the owner insists.
	BearerToken string
	// ForgetBearer removes a stored BearerToken when the owner revokes everything.
	// It returns a note for the owner, or "".
	ForgetBearer func() string
	// RemoteConsole opens /web at the public address too.
	RemoteConsole bool
	// PhonePage shows the approval page to the owner's devices in the tailnet.
	PhonePage bool
	// Started are the settings in the files at the start of this server.
	Started settings.Set
	// Restart is for a switch to another project. Without it, none is possible.
	Restart Restart
	// ApproveInApp is for a server with the app: the owner can approve there with Touch ID.
	ApproveInApp bool

	idleSession time.Duration                       // Zero means sessionTimeout. Tests set it.
	touch       func(context.Context, string) error // Nil means touch.Ask. Tests set it.
}

func (o Options) sessionTimeout() time.Duration {
	if o.idleSession > 0 {
		return o.idleSession
	}
	return sessionTimeout
}

// Handler serves a local MCP server. Remote features use HandlerWith.
func Handler(rt *runtime.Runtime, listenHost string, listenPort int) http.Handler {
	return HandlerWith(rt, Options{Connect: "local", ListenHost: listenHost, ListenPort: listenPort, Workspace: rt.Workspace})
}

// remoteHandler carries the login state to Listen, so that the owner can open
// pairing from another terminal.
type remoteHandler struct {
	http.Handler
	about
}

// localHandler is for local mode, which has no login and no phone.
type localHandler struct {
	http.Handler
	about
}

// HandlerWith serves MCP, health, icons, the audit page, and OAuth when the mode is remote.
func HandlerWith(rt *runtime.Runtime, opt Options) http.Handler {
	if opt.Connect == "" {
		opt.Connect = "local"
	}
	if opt.ListenPort == 0 {
		opt.ListenPort = 7676
	}
	base := "http://127.0.0.1:" + fmt.Sprint(opt.ListenPort)
	if opt.PublicBase != "" {
		base = strings.TrimRight(opt.PublicBase, "/")
	}
	remote := opt.Connect != "local"
	if remote {
		rt.HoldMs = min(rt.HoldMs, runtime.MaxWebHoldMs)
	}
	console := ConsoleURL(opt.ListenPort)
	if remote && opt.RemoteConsole {
		console = base + "/web"
	}
	publicHost := ""
	if public, err := url.Parse(opt.PublicBase); err == nil {
		publicHost = public.Hostname()
	}
	rt.SetAddresses(console, publicHost)
	if remote && !rt.Yolo() {
		rt.SetWebApproval(true, console)
	}
	bearer := &staticBearer{token: strings.TrimSpace(opt.BearerToken)}
	owner := about{rt: rt, opt: opt, address: base + "/mcp", console: console, bearer: bearer, turn: &turning{moved: opt.Restart.Did, served: slices.Clone(opt.Restart.Served)}}
	owner.turn.serveLocked(rt.Root())
	if opt.ApproveInApp {
		rt.SetApproveInApp(touch.Works)
	}
	rt.SetProjects(owner.forGemini())
	mgr := codemode.NewManager()
	if rt != nil {
		rt.OnClose(func() { mgr.CloseAll() })
	}
	var (
		srvMu       sync.Mutex
		cachedInstr string
		cachedSrv   *mcp.Server
	)
	var provider *oauth.Provider
	requireAuth := remote || bearer.token != ""
	accepted := func(header string) bool {
		_, ok := bearerOK(header, provider, bearer)
		return ok || !requireAuth
	}
	requests := &openRequests{}
	stream := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		instr := tools.InstructionsFor(rt)
		srvMu.Lock()
		defer srvMu.Unlock()
		if cachedSrv == nil || cachedInstr != instr {
			cachedInstr = instr
			cachedSrv = newServerWithManager(rt, mgr, instr)
			cachedSrv.AddReceivingMiddleware(checkAgain(accepted), endSessions(rt), showSteps(provider), requests.follow, owner.waitForSwitch, noteClient(rt))
		}
		return cachedSrv
	}, &mcp.StreamableHTTPOptions{JSONResponse: true, SessionTimeout: opt.sessionTimeout()})
	mux := http.NewServeMux()
	resourceMeta := base + "/.well-known/oauth-protected-resource/mcp"
	if remote {
		endpoint := config.ResolveEndpoint(config.Config{
			Connect:       opt.Connect,
			ListenHost:    opt.ListenHost,
			ListenPort:    opt.ListenPort,
			PublicBaseURL: opt.PublicBase,
		})
		provider = oauth.New(opt.OwnerToken, base, oauth.DefaultPath(), endpoint.MCPURLs)
		provider.Print = screen.print
		provider.Routes(mux, base+"/mcp")
		provider.OnRevokeAll = func() string {
			bearer.set("")
			if opt.ForgetBearer == nil {
				return ""
			}
			return opt.ForgetBearer()
		}
		// OAuth sessions of one client share write claims. A static bearer
		// token is not an access token, so AccessClient leaves those claims
		// per MCP session. Local and stdio never register this lookup.
		rt.SetClaimOwnerLookup(func(token string) string {
			id, _ := provider.AccessClient(token)
			return clientOwner(id)
		})
		provider.OnEnd = func(id string) {
			owner := clientOwner(id) // Empty, which means all, when the owner revokes everything.
			requests.end(owner)
			rt.EndClient(owner) // Now a script starts no new command either, so it can end last.
			mgr.CloseScope(owner)
		}
	}
	web.NewGate(opt.OwnerToken, rt, provider, opt.RemoteConsole).Routes(mux)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeHealth(w, rt, opt.Connect, opt.ListenHost, opt.ListenPort)
	})
	mcpHandler := func(w http.ResponseWriter, r *http.Request) {
		// CORS is for browser clients on a remote origin. Local connect is
		// unauthenticated by default, so ACAO * would let any webpage read
		// 127.0.0.1 /mcp responses and invoke tools.
		if remote {
			setMCPCORSHeaders(w)
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		clientID, ok := bearerOK(r.Header.Get("Authorization"), provider, bearer)
		if requireAuth && !ok {
			if remote {
				w.Header().Set("WWW-Authenticate", `Bearer realm="gemfingers", resource_metadata="`+resourceMeta+`"`)
			} else {
				w.Header().Set("WWW-Authenticate", `Bearer realm="gemfingers"`)
			}
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		r, done := requests.start(r, clientOwner(clientID))
		defer done()
		serveMCP(stream, opt.PublicBase, w, r)
	}
	mux.HandleFunc("/mcp", mcpHandler)
	mux.HandleFunc("/mcp/", mcpHandler)
	if remote {
		// Some MCP clients probe the origin root before starting OAuth discovery.
		mux.HandleFunc("/{$}", serveRootProbe)
		owner.login = provider
		if opt.PhonePage {
			owner.phone = newPhonePage(rt)
		}
		return &remoteHandler{Handler: withRequestLog(checkHost(opt.PublicBase, mux)), about: owner}
	}
	return &localHandler{Handler: checkHost(opt.PublicBase, mux), about: owner}
}

// ConsoleURL is the address of the console on this computer.
func ConsoleURL(port int) string { return fmt.Sprintf("http://127.0.0.1:%d/web", port) }

// staticBearer is the static token. Revoking everything clears it while the
// server runs.
type staticBearer struct {
	mu    sync.Mutex
	token string
}

func (b *staticBearer) set(token string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.token = token
}

func (b *staticBearer) gone() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.token == ""
}

func (b *staticBearer) match(presented string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return auth.Match(presented, b.token)
}

// checkAgain checks the token when the whole request is here. The first check is
// at the headers, and the owner can end the connection before the body arrives.
func checkAgain(accepted func(header string) bool) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if extra := req.GetExtra(); extra != nil && !accepted(extra.Header.Get("Authorization")) {
				return nil, errors.New("This connection has ended. The owner must run: gemfingers pair --auto. Then press Connect in Gemini again")
			}
			return next(ctx, method, req)
		}
	}
}

// noteClient writes into the call log, once, what the first client says that it can do.
// So the owner sees whether Gemini could show a page of this server.
func noteClient(rt *runtime.Runtime) mcp.Middleware {
	var once sync.Once
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if session, ok := req.GetSession().(*mcp.ServerSession); ok && method == "tools/call" {
				if about := session.InitializeParams(); about != nil {
					text, err := json.Marshal(map[string]any{"client": about.ClientInfo, "protocol": about.ProtocolVersion, "can": about.Capabilities})
					if err == nil && len(text) <= 4<<10 {
						once.Do(func() { rt.Record("", "client", string(text), "", false) })
					}
				}
			}
			return next(ctx, method, req)
		}
	}
}

// showSteps shows the owner that a new connection got as far as using the tools.
func showSteps(login *oauth.Provider) mcp.Middleware {
	steps := map[string]string{"initialize": "step.initialize", "tools/call": "step.tool"}
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			step, extra := steps[method], req.GetExtra()
			if login != nil && step != "" && extra != nil {
				login.Reached(strings.TrimPrefix(extra.Header.Get("Authorization"), "Bearer "), step)
			}
			return next(ctx, method, req)
		}
	}
}

// endSessions tells the runtime when an MCP session closes: the client ended it
// or it was idle for too long.
func endSessions(rt *runtime.Runtime) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if session, ok := req.GetSession().(*mcp.ServerSession); ok && method == "initialize" {
				go func() {
					_ = session.Wait()
					rt.EndSession(session.ID())
				}()
			}
			return next(ctx, method, req)
		}
	}
}

func setMCPCORSHeaders(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
	// Mcp-Session-Id is sent on post-initialize requests; Last-Event-ID resumes
	// Streamable HTTP SSE. Neither is CORS-safelisted.
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept, MCP-Protocol-Version, Mcp-Session-Id, Last-Event-ID")
	// WWW-Authenticate is not CORS-safelisted: without Expose-Headers a
	// browser client cannot read the OAuth challenge and stalls before
	// dynamic registration.
	w.Header().Set("Access-Control-Expose-Headers", "WWW-Authenticate, Mcp-Session-Id")
}

func serveRootProbe(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD, OPTIONS")
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write([]byte("gemfingers MCP is running\n"))
}

// bearerOK checks the Authorization header of a request. The client ID is empty
// for the static token, which belongs to no client.
func bearerOK(header string, provider *oauth.Provider, static *staticBearer) (clientID string, ok bool) {
	presented, found := strings.CutPrefix(header, "Bearer ")
	if !found {
		return "", false
	}
	if static.match(presented) {
		return "", true
	}
	return provider.AccessClient(presented)
}

// clientOwner is the name under which the runtime keeps what a client has.
func clientOwner(clientID string) string {
	if clientID == "" {
		return ""
	}
	return "client:" + clientID
}

func serveMCP(stream http.Handler, publicBase string, w http.ResponseWriter, r *http.Request) {
	r2 := r.Clone(r.Context())
	r2.URL.Path = strings.TrimPrefix(r.URL.Path, "/mcp")
	if r2.URL.Path == "" {
		r2.URL.Path = "/"
	}
	r2.URL.RawPath = ""
	// The Go MCP SDK rejects a non-loopback Host on a loopback connection.
	// A named tunnel keeps that connection on loopback and sends the public
	// hostname. Rewrite only that configured hostname so every other Host
	// still fails the SDK check.
	if loopbackRequest(r2) && publicHostAllowed(r2.Host, publicBase) {
		r2.Host = "127.0.0.1"
	}
	stream.ServeHTTP(w, r2)
}

func writeHealth(w http.ResponseWriter, rt *runtime.Runtime, connect, host string, port int) {
	if connect == "" {
		connect = "local"
	}
	body := "{" + `"ok":true,"connect":` + jsontext.Quote(connect) + `,"tools":true`
	if connect == "local" {
		local := fmt.Sprintf("http://127.0.0.1:%d/mcp", port)
		body += `,"listen":` + jsontext.Quote(fmt.Sprintf("%s:%d", host, port))
		body += `,"mcp":[` + jsontext.Quote(local) + `]`
		body += `,"workspace":` + jsontext.Quote(rt.Workspace)
	}
	body += `,"implementation":"go"}`
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}

// ListenAndServe runs the local HTTP server until ctx is canceled, then stops commands.
func ListenAndServe(ctx context.Context, rt *runtime.Runtime, host string, port int) error {
	return Listen(ctx, rt, Handler(rt, host, port), host, port)
}

// Listen runs handler until ctx is canceled.
func Listen(ctx context.Context, rt *runtime.Runtime, handler http.Handler, host string, port int) error {
	return listen(ctx, rt, handler, host, port, requestTime)
}

func listen(ctx context.Context, rt *runtime.Runtime, handler http.Handler, host string, port int, readTime time.Duration) error {
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		rt.KillAll()
		return err
	}
	defer screen.drain(500 * time.Millisecond) // After the others, which can still say something.
	switch h := handler.(type) {
	case *remoteHandler:
		defer h.announcePairing()()
		if h.phone != nil {
			defer h.phone.start(ctx)()
		}
	case *localHandler:
		defer h.serveLevel()()
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: min(headerTime, readTime),
		ReadTimeout:       readTime,
		IdleTimeout:       idleTime,
		MaxHeaderBytes:    maxHeaderBytes,
		ConnContext:       withConn,
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(limitConnections(ln, maxConnections))
	}()
	select {
	case <-ctx.Done():
		rt.StopWaiting() // Shutdown gives open requests time, and a call can wait for the owner.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		rt.KillAll()
		return nil
	case err := <-errCh:
		rt.KillAll()
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	}
}

// announcePairing tells the owner who is connected and lets the owner's commands
// in another terminal reach this server. The result stops that.
func (h *remoteHandler) announcePairing() (stop func()) {
	connected := h.login.Connected()
	for _, client := range connected {
		fmt.Println(client)
	}
	if len(connected) == 0 {
		fmt.Println(i18n.T("conn.none", nil))
	}
	fmt.Println(i18n.T("pair.closed", nil))
	closeControl, err := instance.ServeControl(h.command)
	if err != nil {
		fmt.Println(i18n.T("pair.no_control", map[string]any{"error": err}))
		return h.login.Save
	}
	return func() {
		closeControl()
		h.login.Save()
	}
}

// command runs what the owner types in another terminal.
func (h *remoteHandler) command(name string, args url.Values) (string, error) {
	if text, known, err := h.shared(name, args); known {
		return text, err
	}
	switch name {
	case "disconnect":
		return h.login.DisconnectOne(args.Get("id"))
	case "pair":
		if args.Get("json") != "" { // The panel has its own text.
			var keys instance.Keys
			var err error
			if args.Get("auto") != "" {
				_, err = h.login.Pair(true, "")
			} else {
				keys.ID, keys.Secret, err = h.login.PairKeys()
			}
			if err != nil {
				return "", err
			}
			text, err := json.Marshal(keys)
			return string(text), err
		}
		return h.login.Pair(args.Get("auto") != "", args.Get("redirect"))
	case "pair-approve", "pair-deny":
		return h.login.Decide(args.Get("id"), args.Get("code"), name == "pair-approve")
	case "revoke":
		return h.login.RevokeAll()
	case "phone-add":
		return h.addPhone(args.Get("name"), args.Get("json") != "")
	case "connections":
		lines := []string{}
		for _, client := range h.login.Connected() {
			lines = append(lines, client.String())
		}
		if len(lines) == 0 {
			lines = append(lines, i18n.T("conn.none", nil))
		}
		for _, one := range h.login.Asking() {
			lines = append(lines, i18n.T("ask.line", map[string]any{"name": one.Name, "code": one.Code, "since": one.Since.Format("15:04:05")}))
		}
		return strings.Join(lines, "\n"), nil
	}
	return "", errors.New("This server does not know the command " + strconv.Quote(name) + ". Restart it: gemfingers stop, then gemfingers serve")
}
