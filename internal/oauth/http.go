package oauth

import (
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"gemfingers/internal/i18n"
)

const (
	corsHeaders   = "Authorization, Content-Type, MCP-Protocol-Version"
	corsRegister  = "POST, OPTIONS"
	corsToken     = "POST, OPTIONS"
	corsAuthorize = "GET, POST, OPTIONS"
	corsMetadata  = "GET, POST, OPTIONS"

	maxBody = 64 << 10
)

// secretMethods are the ways in which a client may send its secret to /token and
// /revoke. "none" is only for clients that register themselves.
var secretMethods = []string{"client_secret_basic", "client_secret_post"}

// Routes mounts the authorization server and approval form.
func (p *Provider) Routes(mux *http.ServeMux, resource string) {
	mux.HandleFunc("/.well-known/oauth-authorization-server", withCORS(corsMetadata, p.metadata(func() map[string]any {
		base, methods := p.ApprovalBase, secretMethods
		doc := map[string]any{
			"issuer": base, "authorization_endpoint": base + "/authorize",
			"token_endpoint": base + "/token", "revocation_endpoint": base + "/revoke",
			"response_types_supported": []string{"code"}, "grant_types_supported": []string{"authorization_code", "refresh_token"},
			"code_challenge_methods_supported": []string{"S256"}, "scopes_supported": []string{scope},
			"revocation_endpoint_auth_methods_supported": secretMethods,
		}
		open, public := p.registration()
		if open {
			doc["registration_endpoint"] = base + "/register"
		}
		if open || public {
			methods = append(slices.Clone(methods), "none")
		}
		doc["token_endpoint_auth_methods_supported"] = methods
		return doc
	})))
	resourceDoc := withCORS(corsMetadata, p.metadata(func() map[string]any {
		return map[string]any{
			"resource": resource, "authorization_servers": []string{p.ApprovalBase},
			"scopes_supported": []string{scope}, "bearer_methods_supported": []string{"header"},
		}
	}))
	// RFC 9728: the origin-wide document and the path-aware /mcp document.
	mux.HandleFunc("/.well-known/oauth-protected-resource", resourceDoc)
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", resourceDoc)
	mux.HandleFunc("/register", withCORS(corsRegister, p.register))
	mux.HandleFunc("/authorize", withCORS(corsAuthorize, p.authorize))
	mux.HandleFunc("/token", withCORS(corsToken, p.token))
	mux.HandleFunc("/revoke", withCORS(corsToken, p.revoke))
	mux.HandleFunc(approvePath, p.approveHTTP)
}

// metadata serves a document that changes when pairing opens, so nobody may keep
// a copy.
func (p *Provider) metadata(doc func() map[string]any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		p.mu.Lock()
		if p.pairingOpenLocked("") {
			p.stepLocked(p.pairing.steps, "step.metadata", Client{})
		}
		p.mu.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, doc())
	}
}

func withCORS(methods string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", methods)
		w.Header().Set("Access-Control-Allow-Headers", corsHeaders)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next(w, r)
	}
}

func (p *Provider) register(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if err := p.mayRegister(); err != nil {
		writeError(w, err)
		return
	}
	var body struct {
		RedirectURIs            []string `json:"redirect_uris"`
		ClientName              string   `json:"client_name"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&body) != nil {
		p.showNotRegistered("reg.json", "")
		oauthErr(w, http.StatusBadRequest, "invalid_client_metadata", "body is not JSON")
		return
	}
	method := body.TokenEndpointAuthMethod
	switch method {
	case "":
		// Same default as the Python MCP SDK's registration handler.
		method = "client_secret_post"
	case "none", "client_secret_post", "client_secret_basic":
	default:
		p.showNotRegistered("reg.method", method)
		oauthErr(w, http.StatusBadRequest, "invalid_client_metadata", "token_endpoint_auth_method is not supported")
		return
	}
	client := Client{Name: body.ClientName, Redirects: body.RedirectURIs, AuthMethod: method}
	if method != "none" {
		client.Secret = secret(32)
	}
	stored, err := p.Register(client)
	if err != nil {
		writeError(w, err)
		return
	}
	grants := body.GrantTypes
	if len(grants) == 0 {
		grants = []string{"authorization_code", "refresh_token"}
	}
	responses := body.ResponseTypes
	if len(responses) == 0 {
		responses = []string{"code"}
	}
	payload := map[string]any{
		"client_id":                  stored.ID,
		"redirect_uris":              stored.Redirects,
		"grant_types":                grants,
		"response_types":             responses,
		"token_endpoint_auth_method": method,
		"client_id_issued_at":        time.Now().Unix(),
		"scope":                      scope,
	}
	if stored.Name != "" {
		payload["client_name"] = stored.Name
	}
	if method != "none" {
		payload["client_secret"] = stored.Secret
		payload["client_secret_expires_at"] = 0
	}
	writeJSONCode(w, http.StatusCreated, payload)
}

func (p *Provider) authorize(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	q := authorizeValues(r)
	client, ok := p.Client(q.Get("client_id"))
	if _, open := p.PairingOpen(); !ok && open {
		http.Error(w, "Unknown client ID. Remove the custom app in Gemini and add it again: with the address only, or with the client ID and secret that gemfingers pair prints on the computer that runs GemFingers.", http.StatusBadRequest)
		return
	}
	if method := strings.TrimSpace(q.Get("code_challenge_method")); method != "" && method != "S256" {
		oauthErr(w, http.StatusBadRequest, "invalid_request", "code_challenge_method must be S256; plain is not accepted")
		return
	}
	target, cookie, err := p.Authorize(client, q.Get("redirect_uri"), q.Get("code_challenge"), q.Get("resource"), q.Get("state"))
	if err == errClosed {
		text := "oauth.closed"
		if ok {
			text = "oauth.closed_known"
		}
		// This request comes from a browser, probably the owner's own.
		setApprovalHeaders(w, "")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("<!doctype html><meta charset=\"utf-8\"><title>GemFingers</title><main><h1>" +
			html.EscapeString(i18n.T("oauth.closed_title", nil)) + "</h1><p>" + html.EscapeString(i18n.T(text, nil)) +
			"</p><p><code>gemfingers pair --auto</code></p></main>"))
		return
	}
	if err != nil {
		writeError(w, err)
		return
	}
	if cookie != nil {
		http.SetCookie(w, cookie)
	}
	http.Redirect(w, r, target, http.StatusFound)
}

// authorizeValues reads GET query parameters and, for POST, form or JSON bodies.
// Body values replace the same query key so a registered client that puts
// client_id only in the body is not treated as unknown.
func authorizeValues(r *http.Request) url.Values {
	out := url.Values{}
	for key, values := range r.URL.Query() {
		for _, value := range values {
			out.Add(key, value)
		}
	}
	if r.Method != http.MethodPost {
		return out
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	if err != nil {
		return out
	}
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return out
	}
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "json") || (!strings.Contains(ct, "form") && trimmed[0] == '{') {
		var raw map[string]any
		if json.Unmarshal([]byte(trimmed), &raw) == nil {
			for key, value := range raw {
				out.Set(key, paramString(value))
			}
			return out
		}
		if strings.Contains(ct, "json") {
			return out
		}
	}
	parsed, err := url.ParseQuery(trimmed)
	if err != nil {
		return out
	}
	for key, values := range parsed {
		if len(values) == 0 {
			continue
		}
		out.Set(key, values[len(values)-1])
	}
	return out
}

func paramString(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case float64:
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10)
		}
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(typed)
	case []any:
		parts := make([]string, 0, len(typed))
		for _, item := range typed {
			parts = append(parts, paramString(item))
		}
		return strings.Join(parts, " ")
	default:
		if value == nil {
			return ""
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return ""
		}
		return string(encoded)
	}
}

func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	issued, err := p.tokenRequest(r)
	if err != nil {
		// Only bad requests use the budget. The credentials are long random
		// strings, so a good request is always answered, also during a flood.
		if !p.badTokens.Take() {
			err = errBusy
		}
		writeError(w, err)
		return
	}
	writeJSON(w, issued)
}

func (p *Provider) tokenRequest(r *http.Request) (issued *Issued, err error) {
	values := formValues(r)
	clientID, clientSecret, bad := clientCredentials(r, values)
	if bad != nil {
		return nil, bad
	}
	defer func() {
		if err != nil {
			p.showProblem(clientID, err)
		}
	}()
	if bad := p.authenticateClient(clientID, clientSecret); bad != nil {
		return nil, bad
	}
	switch values.Get("grant_type") {
	case "authorization_code":
		return p.ExchangeCode(clientID, values.Get("code"), values.Get("code_verifier"), values.Get("redirect_uri"))
	case "refresh_token":
		return p.ExchangeRefresh(clientID, values.Get("refresh_token"))
	default:
		return nil, &Error{"unsupported_grant_type", "grant_type must be authorization_code or refresh_token"}
	}
}

// showProblem tells the owner why a client that this server knows got no tokens.
// A wrong secret is the most likely mistake, and Gemini does not show the reason.
func (p *Provider) showProblem(clientID string, err error) {
	client, known := p.Client(clientID)
	if known && p.problems.Take() {
		p.Print(i18n.T("pair.no_tokens", map[string]any{"name": client.label(), "error": err}))
	}
}

// revoke is RFC 7009. Google calls it when the owner disconnects the app. The
// answer depends on the client's credentials and never on the token, so it does
// not show whether a token exists.
func (p *Provider) revoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	values := formValues(r)
	clientID := ""
	if values.Has("client_id") || values.Has("client_secret") || r.Header.Get("Authorization") != "" {
		id, clientSecret, bad := clientCredentials(r, values)
		if bad == nil {
			bad = p.authenticateClient(id, clientSecret)
		}
		if bad != nil {
			if !p.badTokens.Take() {
				bad = errBusy
			}
			writeError(w, bad)
			return
		}
		clientID = id
	}
	if values.Get("token") == "" {
		writeError(w, &Error{"invalid_request", "token is required"})
		return
	}
	p.RevokeToken(clientID, values.Get("token"))
	w.WriteHeader(http.StatusOK)
}

// formValues reads the body of a request to /token or /revoke, a form or JSON.
func formValues(r *http.Request) url.Values {
	body, _ := io.ReadAll(io.LimitReader(r.Body, maxBody))
	values, _ := url.ParseQuery(string(body))
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		var raw map[string]string
		_ = json.Unmarshal(body, &raw)
		for k, v := range raw {
			values.Set(k, v)
		}
	}
	return values
}

// clientCredentials reads the client id and secret from the form body, HTTP
// Basic, or both. Gemini Web sends Basic and omits client_id from the body;
// other clients send client_secret_post. When both are present they must agree.
// RFC 6749 §2.3.1 percent-encodes the Basic user-id and password.
func clientCredentials(r *http.Request, form url.Values) (string, string, *Error) {
	formID := form.Get("client_id")
	formSecret := form.Get("client_secret")
	basicID, basicSecret, basic, malformed := parseBasic(r)
	if malformed {
		return "", "", &Error{"invalid_client", "Authorization header is not valid HTTP Basic"}
	}
	if basic {
		if formID != "" && formID != basicID {
			return "", "", &Error{"invalid_request", "client_id does not match HTTP Basic"}
		}
		if formSecret != "" && formSecret != basicSecret {
			return "", "", &Error{"invalid_request", "client_secret does not match HTTP Basic"}
		}
		if formID == "" {
			formID = basicID
		}
		if formSecret == "" {
			formSecret = basicSecret
		}
	}
	if formID == "" {
		return "", "", &Error{"invalid_request", "client_id is required"}
	}
	return formID, formSecret, nil
}

func parseBasic(r *http.Request) (id, secret string, present, malformed bool) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if header == "" {
		return "", "", false, false
	}
	scheme, rest, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Basic") {
		return "", "", false, false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rest))
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(strings.TrimSpace(rest))
	}
	if err != nil {
		return "", "", true, true
	}
	user, pass, ok := strings.Cut(string(raw), ":")
	if !ok {
		return "", "", true, true
	}
	user, errUser := url.QueryUnescape(user)
	pass, errPass := url.QueryUnescape(pass)
	if errUser != nil || errPass != nil {
		return "", "", true, true
	}
	return user, pass, true, false
}

// authenticateClient checks a confidential client's secret. Public clients
// (method none, or a client stored before secrets were persisted) have no secret.
// A confidential method with no stored secret is rejected: nothing would be checked.
func (p *Provider) authenticateClient(id, secret string) *Error {
	client, ok := p.Client(id)
	failed := &Error{"invalid_client", "The client ID or the client secret is wrong. Compare them in Gemini with what gemfingers pair printed, or run it again and enter the new ones"}
	if !ok {
		return failed
	}
	if client.AuthMethod != "" && client.AuthMethod != "none" && client.SecretHash == "" {
		return failed
	}
	if client.SecretHash != "" && !hmac.Equal([]byte(client.SecretHash), []byte(tokenHash(secret))) {
		return failed
	}
	return nil
}

// writeError answers with an OAuth error and the HTTP status that belongs to it.
func writeError(w http.ResponseWriter, err error) {
	oe, ok := err.(*Error)
	if !ok {
		oe = &Error{"invalid_request", err.Error()}
	}
	status := http.StatusBadRequest
	switch {
	case oe == errBusy:
		status = http.StatusTooManyRequests
		w.Header().Set("Retry-After", "5")
	case oe == errClosed, oe == errNoRegister, oe == errUnapproved:
		status = http.StatusForbidden
	case oe.Code == "invalid_client":
		status = http.StatusUnauthorized
		w.Header().Set("WWW-Authenticate", `Basic realm="gemfingers"`)
	}
	oauthErr(w, status, oe.Code, oe.Description)
}

// setApprovalHeaders is for the pages of the login. Without a script, none may run.
func setApprovalHeaders(w http.ResponseWriter, script string) {
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	// No form-action here. Browsers apply it to every redirect after the form, and
	// Google sends the browser on to a second address, so the login would stop.
	policy := "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'"
	if script != "" {
		policy += "; script-src '" + scriptHash(script) + "'; connect-src 'self'"
	}
	w.Header().Set("Content-Security-Policy", policy)
}

func (p *Provider) approveHTTP(w http.ResponseWriter, r *http.Request) {
	setApprovalHeaders(w, "")
	switch r.Method {
	case http.MethodGet:
		q := r.URL.Query()
		if !q.Has("news") {
			p.show(w, r, q.Get("txn"), "", http.StatusOK)
		} else if !p.news(r, q.Get("txn")) {
			w.WriteHeader(http.StatusNoContent) // The request log leaves these out.
		}
		return
	case http.MethodPost:
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	_ = r.ParseForm()
	txn := r.FormValue("txn")
	if p.strange(r, txn) {
		p.show(w, r, txn, "", http.StatusForbidden)
		return
	}
	target, err := p.Approve(txn, r.FormValue("owner_token"))
	if err != nil {
		desc := err.Error()
		if oe, ok := err.(*Error); ok {
			desc = oe.Description
		}
		status := http.StatusUnauthorized
		if err == errBusy {
			status = http.StatusTooManyRequests
		}
		p.show(w, r, txn, desc, status)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// show answers with the page of a request, or sends its browser on.
func (p *Provider) show(w http.ResponseWriter, r *http.Request, txn, message string, status int) {
	out := p.page(r, txn, message)
	if out.target != "" {
		http.Redirect(w, r, out.target, http.StatusSeeOther)
		return
	}
	setApprovalHeaders(w, out.script)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(out.body))
}

func writeJSON(w http.ResponseWriter, v any) {
	writeJSONCode(w, http.StatusOK, v)
}

func writeJSONCode(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func oauthErr(w http.ResponseWriter, status int, code, desc string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": desc})
}
