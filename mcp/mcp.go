// Package mcp implements a stateless MCP (Model Context Protocol) Streamable
// HTTP server for use with AWS Lambda and AWS Bedrock AgentCore.
//
// The server handles JSON-RPC 2.0 requests over plain HTTP POST. It speaks the
// stateless 2026-07-28 revision of the MCP spec (server/discover, tools/list,
// tools/call, with the version in each request's _meta) and, on the same
// endpoint, the initialize-based revisions 2025-03-26 to 2025-11-25
// (initialize, ping, tools/list, tools/call).
//
// # Basic Usage
//
// Define tools and register them with the dindenault App via WithMCP:
//
//	app := dindenault.New(logger,
//	    dindenault.WithMCP("/mcp",
//	        mcp.Tool{
//	            Name:        "search_articles",
//	            Description: "Search articles in the content archive",
//	            InputSchema: json.RawMessage(`{
//	                "type": "object",
//	                "properties": {
//	                    "query": {"type": "string", "description": "Search query"}
//	                },
//	                "required": ["query"]
//	            }`),
//	            Handler: func(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
//	                // Use mcp.AuthorizationFromContext(ctx) to access the JWT.
//	                var args struct{ Query string `json:"query"` }
//	                _ = json.Unmarshal(input, &args)
//	                return json.Marshal(map[string]any{"results": []string{}})
//	            },
//	        },
//	    ),
//	)
//
// # Authentication
//
// The Authorization header from the incoming HTTP request is forwarded to
// tool handlers via the context. Use AuthorizationFromContext to retrieve it:
//
//	func myHandler(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
//	    token := mcp.AuthorizationFromContext(ctx) // e.g. "Bearer eyJ..."
//	    // ...
//	}
//
// # Text and images
//
// A Handler's JSON becomes the result's one text block. A tool that also
// returns an image, a thumbnail for example, sets ContentHandler instead and
// returns the blocks itself:
//
//	ContentHandler: func(ctx context.Context, input json.RawMessage) ([]mcp.Content, error) {
//	    return []mcp.Content{mcp.TextContent(doc), mcp.ImageContent(thumb, "image/jpeg")}, nil
//	},
//
// # Audit and correlation
//
// Every tools/call writes one AuditEvent (see audit.go) — caller org and
// subject, tool, outcome, duration and the X-Correlation-Id / X-Turn-Id /
// traceparent headers the caller sent — to DefaultAuditSink (JSON lines on
// stdout). Arguments and results are fingerprinted, never recorded. Use
// Server.WithAuditSink to send events elsewhere, or DisableAudit to turn it
// off. Tool handlers read the correlation values with CorrelationFromContext;
// NewHTTPClient forwards them downstream.
//
// # Asking the user
//
// On 2026-07-28 requests from clients that declared elicitation, a tool can
// ask the user a question and get the answer on a second call (multi
// round-trip requests): return RequireInput from the handler, read the answer
// with InputFromContext. Server.WithInputRequired supplies the key that signs
// the state between the two calls; see input.go.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/navigacontentlab/dindenault/navigaid"
)

// contextKey is an unexported type for context keys in this package.
type contextKey int

const (
	authorizationKey contextKey = iota
)

// methodToolsCall is the JSON-RPC method that invokes a tool.
const methodToolsCall = "tools/call"

// supportedProtocolVersions lists the MCP spec versions this server speaks,
// newest first. initialize answers with the one the client asks for when it is
// in this list (see negotiateProtocolVersion). The server is stateless and
// exposes tools only, so the differences between these versions that matter
// here are limited to what initialize returns.
var supportedProtocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26"} //nolint:gochecknoglobals // fixed table

// defaultProtocolVersion is what initialize answers when the client names no
// usable version. It is the version this server always answered before it
// negotiated, and the oldest one it supports.
const defaultProtocolVersion = "2025-03-26"

var protocolVersionRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// negotiateProtocolVersion picks the protocol version for an initialize
// request, following the MCP lifecycle rule: a requested version the server
// supports is echoed; otherwise the server answers with another version it
// supports.
//
// For a requested date that is not supported, that is the newest supported
// version that is not newer than the request: a client from the future gets our
// newest, a client between two of ours gets the older of them. A client older
// than everything we support, or one that sent nothing usable, gets
// defaultProtocolVersion — the same answer it got before negotiation existed.
func negotiateProtocolVersion(requested string) string {
	for _, v := range supportedProtocolVersions {
		if v == requested {
			return v
		}
	}

	if protocolVersionRe.MatchString(requested) {
		for _, v := range supportedProtocolVersions {
			if v <= requested { // ISO dates compare correctly as strings
				return v
			}
		}
	}

	return defaultProtocolVersion
}

// JSON-RPC 2.0 error codes.
const (
	codeParseError     = -32700
	codeInvalidParams  = -32602
	codeMethodNotFound = -32601

	methodInitialize = "initialize"
	methodPing       = "ping"
	methodDiscover   = "server/discover"
	methodToolsList  = "tools/list"

	// codePermissionDenied is in the JSON-RPC implementation-defined
	// server error range (-32000 to -32099).
	codePermissionDenied = -32001
)

// defaultInputSchema is used when a Tool does not specify an InputSchema.
var defaultInputSchema = json.RawMessage(`{"type":"object","properties":{}}`)

// AuthorizationFromContext retrieves the raw Authorization header value
// (e.g. "Bearer eyJ...") from the context. Returns an empty string if
// not present.
//
// If no raw header was captured but the context carries validated auth
// information (set by mcp.AuthMiddleware, navigaid.HTTPMiddleware, or a
// navigaid Connect interceptor), the bearer token is reconstructed from
// it. This makes the function work with any of dindenault's
// authentication entry points.
func AuthorizationFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(authorizationKey).(string); ok && v != "" {
		return v
	}

	if auth, err := navigaid.GetAuth(ctx); err == nil && auth.AccessToken != "" {
		return "Bearer " + auth.AccessToken
	}

	return ""
}

// ToolHandler is the function signature for MCP tool handlers.
//
// ctx may carry an Authorization header — use AuthorizationFromContext.
// input is the raw JSON arguments object sent by the caller.
// The returned value should be a valid JSON value (object, array, string, …).
type ToolHandler func(ctx context.Context, input json.RawMessage) (json.RawMessage, error)

// Tool defines a single callable tool exposed by the MCP server.
type Tool struct {
	// Name is the tool identifier seen by the AI model (e.g. "search_articles").
	Name string

	// Description explains what the tool does. The model uses this to decide
	// when to call the tool, so make it clear and specific.
	Description string

	// InputSchema is a JSON Schema object that describes the tool's arguments.
	// If nil, defaults to {"type":"object","properties":{}}.
	InputSchema json.RawMessage

	// RequiredPermissions lists organization-level permissions that the
	// authenticated caller must hold for the tool to be invoked. The
	// check uses the validated claims placed in the context by
	// mcp.AuthMiddleware (i.e. WithMCPAuth). If permissions are listed
	// but the request carries no validated auth information, the call
	// is rejected — so a tool with RequiredPermissions cannot
	// accidentally be exposed unauthenticated.
	//
	// Leave empty to handle authorization in the Handler itself.
	RequiredPermissions []string

	// AnyPermissions lists organization-level permissions of which the
	// caller must hold at least one (OR). It is checked in addition to
	// RequiredPermissions and, like it, rejects calls without validated
	// auth information. Leave empty to skip the check.
	AnyPermissions []string

	// Annotations are optional hints about the tool's behavior, sent in
	// tools/list. Clients use them for UX decisions, e.g. skipping the
	// confirmation prompt for read-only tools. They are hints, not a
	// security boundary. Leave nil to send none.
	Annotations *ToolAnnotations

	// Handler is invoked when the tool is called. Its JSON is the result's
	// one text block.
	Handler ToolHandler

	// ContentHandler is invoked instead of Handler when set, for a result of
	// several content blocks, such as text and an image. Set one of the two.
	ContentHandler ContentHandler

	// UI optionally links the tool to an MCP Apps page (a UIResource given
	// to WithUIResources), sent as _meta.ui in tools/list. A host that
	// supports MCP Apps shows the page with the tool's result; others show
	// the text result, so the tool must still return one. With a UI, a
	// Handler's JSON object is also sent as the result's structuredContent,
	// where the page reads it.
	UI *ToolUI
}

// ToolAnnotations describes a tool's behavior as defined by the MCP spec.
// Unset hints take the spec defaults: readOnlyHint false, destructiveHint
// true, idempotentHint false, openWorldHint true.
type ToolAnnotations struct {
	// Title is a human-readable name for the tool.
	Title string `json:"title,omitempty"`

	// ReadOnlyHint reports that the tool does not modify its environment.
	ReadOnlyHint *bool `json:"readOnlyHint,omitempty"`

	// DestructiveHint reports that the tool may perform destructive
	// updates. Only meaningful when ReadOnlyHint is false.
	DestructiveHint *bool `json:"destructiveHint,omitempty"`

	// IdempotentHint reports that repeated calls with the same arguments
	// have no additional effect. Only meaningful when ReadOnlyHint is false.
	IdempotentHint *bool `json:"idempotentHint,omitempty"`

	// OpenWorldHint reports that the tool interacts with external entities.
	OpenWorldHint *bool `json:"openWorldHint,omitempty"`
}

// readOnly reports the tool's readOnlyHint, false for a nil tool or no hint.
func (t *Tool) readOnly() bool {
	return t != nil && t.Annotations != nil && t.Annotations.ReadOnlyHint != nil && *t.Annotations.ReadOnlyHint
}

// ReadOnly returns annotations for a tool that only reads data.
func ReadOnly() *ToolAnnotations {
	readOnly := true

	return &ToolAnnotations{ReadOnlyHint: &readOnly}
}

// Server implements a stateless MCP Streamable HTTP server.
// It satisfies http.Handler and can be mounted on any path.
type Server struct {
	name    string
	version string
	// title and description are optional; they are only sent when set.
	title       string
	description string
	websiteURL  string
	icons       []Icon
	// instructions are sent in the initialize result when set.
	instructions string
	tools        []Tool
	toolMap      map[string]*Tool
	audit        AuditSink
	// skills are served when set (WithSkills).
	skills *Skills
	// prompts are offered when set (WithPrompts).
	prompts   []Prompt
	promptMap map[string]*Prompt
	// signer signs requestState; nil until WithInputRequired.
	signer *stateSigner
	// uiResources are the MCP Apps pages (WithUIResources).
	uiResources []UIResource
	uiMap       map[string]*UIResource
}

// ServerInfo identifies the server to clients in the initialize response
// (serverInfo). Registries and MCP clients show it to people.
type ServerInfo struct {
	// Name is the machine-readable server name, e.g. "naviga-editorial-mcp".
	// It also becomes the "service" field of audit events.
	Name string
	// Version is the server's own version, e.g. its release tag.
	Version string
	// Title is an optional human-readable name.
	Title string
	// Description is an optional one-line summary of what the server does.
	Description string
	// WebsiteURL is an optional address of the server's or product's web
	// page (spec 2025-11-25).
	WebsiteURL string
	// Icons are optional icons for clients to show next to the server
	// (spec 2025-11-25).
	Icons []Icon
	// Instructions optionally tell the model how to use the server's tools
	// together: the concepts behind them, which tool to call first, what an
	// empty result can mean. Clients may add them to the system prompt. They
	// are sent as the initialize result's instructions (spec 2025-03-26 and
	// later); server/discover of the stateless revision does not carry them.
	Instructions string
}

// Icon is an image a client may show for the server, as in the MCP spec:
// an https: or data: URI, optionally with its MIME type, its sizes
// ("48x48", "any" for SVG) and the theme it is made for ("light" or
// "dark").
type Icon struct {
	Src      string   `json:"src"`
	MimeType string   `json:"mimeType,omitempty"`
	Sizes    []string `json:"sizes,omitempty"`
	Theme    string   `json:"theme,omitempty"`
}

// NewServer creates an MCP server with the given identity and tools.
// name and version appear in the initialize response (informational for clients).
func NewServer(name, version string, tools ...Tool) *Server {
	s := &Server{
		name:    name,
		version: version,
		tools:   tools,
		toolMap: make(map[string]*Tool, len(tools)),
		audit:   DefaultAuditSink,
	}

	for i := range tools {
		s.toolMap[tools[i].Name] = &s.tools[i]
	}

	return s
}

// WithInfo overrides how the server identifies itself in the initialize
// response. Only non-empty fields are applied, so the name and version given to
// NewServer stay unless replaced. It returns s for chaining and must be called
// before the server starts handling requests.
func (s *Server) WithInfo(info ServerInfo) *Server {
	if info.Name != "" {
		s.name = info.Name
	}

	if info.Version != "" {
		s.version = info.Version
	}

	if info.Title != "" {
		s.title = info.Title
	}

	if info.Description != "" {
		s.description = info.Description
	}

	if info.WebsiteURL != "" {
		s.websiteURL = info.WebsiteURL
	}

	if len(info.Icons) > 0 {
		s.icons = append([]Icon(nil), info.Icons...)
	}

	if info.Instructions != "" {
		s.instructions = info.Instructions
	}

	return s
}

// WithAuditSink replaces the sink that receives one AuditEvent per tools/call
// (DefaultAuditSink unless set). Pass DisableAudit to turn auditing off; nil
// restores the default. It returns s for chaining and must be called before
// the server starts handling requests.
func (s *Server) WithAuditSink(sink AuditSink) *Server {
	if sink == nil {
		sink = DefaultAuditSink
	}

	s.audit = sink

	return s
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed — MCP requires POST", http.StatusMethodNotAllowed)

		return
	}

	var req jsonRPCRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, nil, codeParseError, "Parse error: "+err.Error())

		return
	}

	// Propagate Authorization and correlation headers into context for tool
	// handlers.
	ctx := withCorrelation(r.Context(), r)
	if auth := r.Header.Get("Authorization"); auth != "" {
		ctx = context.WithValue(ctx, authorizationKey, auth)
	}

	if version, meta, ok := modernVersion(req.Params); ok && req.Method != methodInitialize {
		s.serveModern(ctx, w, r, &req, version, meta)

		return
	}

	if isModernHeader(r.Header.Get(headerProtocolVersion)) {
		writeErrorStatus(w, http.StatusBadRequest, req.ID, codeInvalidParams,
			"Invalid params: _meta."+metaProtocolVersion+" is required", nil)

		return
	}

	// Notifications get no response body.
	if len(req.ID) == 0 && strings.HasPrefix(req.Method, "notifications/") {
		w.WriteHeader(http.StatusAccepted)

		return
	}

	switch req.Method {
	case methodInitialize:
		s.handleInitialize(w, &req)
	case methodPing:
		writeResult(w, req.ID, struct{}{})
	case methodToolsList:
		s.handleToolsList(w, &req, false)
	case methodToolsCall:
		s.handleToolsCall(ctx, w, &req, false)
	default:
		if s.handlePrompts(ctx, w, &req, false) || s.handleSkills(w, &req, false) {
			return
		}

		writeError(w, req.ID, codeMethodNotFound, "Method not found: "+req.Method)
	}
}

// serveModern handles a request of a stateless revision (2026-07-28).
func (s *Server) serveModern(
	ctx context.Context, w http.ResponseWriter, r *http.Request, req *jsonRPCRequest, version string, meta requestMeta,
) {
	if len(req.ID) == 0 {
		// This revision defines no client notifications over HTTP; accept and ignore.
		w.WriteHeader(http.StatusAccepted)

		return
	}

	if !validateModern(w, r, req, version, meta) {
		return
	}

	switch req.Method {
	case methodDiscover:
		s.handleDiscover(w, req)
	case methodToolsList:
		s.handleToolsList(w, req, true)
	case methodToolsCall:
		s.handleToolsCall(ctx, w, req, true)
	default:
		if s.handlePrompts(ctx, w, req, true) || s.handleSkills(w, req, true) {
			return
		}

		writeErrorStatus(w, http.StatusNotFound, req.ID, codeMethodNotFound, "Method not found: "+req.Method, nil)
	}
}

func (s *Server) handleInitialize(w http.ResponseWriter, req *jsonRPCRequest) {
	// A client that sends no params, or malformed ones, simply gets the default.
	var params struct {
		ProtocolVersion string `json:"protocolVersion"`
	}

	_ = json.Unmarshal(req.Params, &params)

	writeResult(w, req.ID, initializeResult{
		ProtocolVersion: negotiateProtocolVersion(params.ProtocolVersion),
		Capabilities:    s.capabilities(),
		ServerInfo:      s.info(),
		Instructions:    s.instructions,
	})
}

func (s *Server) info() serverInfo {
	return serverInfo{
		Name: s.name, Version: s.version, Title: s.title, Description: s.description,
		WebsiteURL: s.websiteURL, Icons: s.icons,
	}
}

func (s *Server) handleToolsList(w http.ResponseWriter, req *jsonRPCRequest, modern bool) {
	defs := make([]toolDefinition, 0, len(s.tools))

	for _, t := range s.tools {
		schema := t.InputSchema
		if schema == nil {
			schema = defaultInputSchema
		}

		defs = append(defs, toolDefinition{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: schema,
			Annotations: t.Annotations,
			Meta:        toolMeta(&t),
		})
	}

	res := toolsListResult{Tools: defs}
	if modern {
		res.ResultType, res.TTLMillis, res.CacheScope = resultComplete, listTTLMillis, cacheScopePublic
	}

	writeResult(w, req.ID, res)
}

func (s *Server) handleToolsCall(ctx context.Context, w http.ResponseWriter, req *jsonRPCRequest, modern bool) {
	resultType := ""
	if modern {
		resultType = resultComplete
	}

	start := time.Now()

	var params toolsCallParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		s.emitAudit(ctx, start, nil, params.Name, nil, 0, OutcomeInvalidParams, err.Error())
		writeError(w, req.ID, codeInvalidParams, "Invalid params: "+err.Error())

		return
	}

	ctx = withMetaTraceParent(ctx, params.Meta)

	args := params.Arguments
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}

	tool, ok := s.toolMap[params.Name]
	if !ok {
		s.emitAudit(ctx, start, nil, params.Name, args, 0, OutcomeUnknownTool, "")
		writeError(w, req.ID, codeInvalidParams, fmt.Sprintf("Unknown tool: %q", params.Name))

		return
	}

	if len(tool.RequiredPermissions) > 0 || len(tool.AnyPermissions) > 0 {
		authInfo, err := navigaid.GetAuth(ctx)
		if err != nil {
			s.emitAudit(ctx, start, tool, params.Name, args, 0, OutcomeUnauthenticated, "no validated auth")
			writeError(w, req.ID, codePermissionDenied,
				fmt.Sprintf("Tool %q requires authentication", params.Name))

			return
		}

		if !authInfo.Claims.HasPermissionsInOrganisation(tool.RequiredPermissions...) {
			s.emitAudit(ctx, start, tool, params.Name, args, 0, OutcomeDenied,
				fmt.Sprintf("missing permissions: %v", tool.RequiredPermissions))
			writeError(w, req.ID, codePermissionDenied,
				fmt.Sprintf("Tool %q requires permissions: %v", params.Name, tool.RequiredPermissions))

			return
		}

		if len(tool.AnyPermissions) > 0 && !authInfo.Claims.HasAnyPermissionInOrganisation(tool.AnyPermissions...) {
			s.emitAudit(ctx, start, tool, params.Name, args, 0, OutcomeDenied,
				fmt.Sprintf("missing any of permissions: %v", tool.AnyPermissions))
			writeError(w, req.ID, codePermissionDenied,
				fmt.Sprintf("Tool %q requires one of permissions: %v", params.Name, tool.AnyPermissions))

			return
		}
	}

	in, ok := s.callInput(ctx, w, req, &params, tool, args, modern, start)
	if !ok {
		return
	}

	content, err := tool.call(context.WithValue(ctx, inputKey{}, in), args)

	if ire := (*InputRequiredError)(nil); errors.As(err, &ire) {
		err = ErrInputNotSupported

		if in.canElicit {
			res, buildErr := s.inputRequiredResult(ctx, params.Name, args, ire)
			if buildErr == nil {
				s.emitAudit(ctx, start, tool, params.Name, args, 0, OutcomeInputRequired, "")
				writeResult(w, req.ID, res)

				return
			}

			err = buildErr
		}
	}

	if err != nil {
		s.emitAudit(ctx, start, tool, params.Name, args, 0, OutcomeToolError, err.Error())
		// Per MCP spec, tool execution errors are returned as a successful
		// JSON-RPC response with isError=true in the result.
		writeResult(w, req.ID, toolsCallResult{
			ResultType: resultType,
			Content:    []Content{TextContent("Error: " + err.Error())},
			IsError:    true,
		})

		return
	}

	size := 0
	for _, c := range content {
		size += c.size()
	}

	s.emitAudit(ctx, start, tool, params.Name, args, size, OutcomeOK, "")
	writeResult(w, req.ID, toolsCallResult{
		ResultType:        resultType,
		Content:           content,
		StructuredContent: structuredContent(tool, content),
	})
}

// callInput works out what the handler may ask and has been answered. For a
// 2026-07-28 retry it verifies the requestState; a state that fails, or input
// that cannot be read, is refused with -32602 and HTTP 400, and false is
// returned.
func (s *Server) callInput(
	ctx context.Context, w http.ResponseWriter, req *jsonRPCRequest, params *toolsCallParams,
	tool *Tool, args json.RawMessage, modern bool, start time.Time,
) (Input, bool) {
	if !modern {
		return Input{}, true
	}

	in := Input{canElicit: s.signer != nil && clientCanElicitForm(params.Meta), ui: clientSupportsUI(params.Meta)}

	refuse := func(msg string) (Input, bool) {
		s.emitAudit(ctx, start, tool, params.Name, args, 0, OutcomeInvalidParams, msg)
		writeErrorStatus(w, http.StatusBadRequest, req.ID, codeInvalidParams, "Invalid params: "+msg, nil)

		return Input{}, false
	}

	if len(params.InputResponses) > 0 && string(params.InputResponses) != "null" {
		if err := json.Unmarshal(params.InputResponses, &in.responses); err != nil || in.responses == nil {
			return refuse("inputResponses must be an object")
		}
	}

	if len(params.RequestState) == 0 || string(params.RequestState) == "null" {
		return in, true
	}

	var token string
	if err := json.Unmarshal(params.RequestState, &token); err != nil {
		return refuse("requestState must be a string")
	}

	if s.signer == nil {
		return refuse(errRequestState.Error() + ": this server issues none")
	}

	data, err := s.signer.verify(ctx, token, params.Name, args)
	if err != nil {
		return refuse(err.Error())
	}

	in.retry, in.state = true, data

	return in, true
}

// emitAudit sends one AuditEvent for a tools/call. tool is nil when the call
// never resolved to a registered tool.
func (s *Server) emitAudit(
	ctx context.Context, start time.Time, tool *Tool, name string,
	args json.RawMessage, resultBytes int, outcome, errText string,
) {
	if s.audit == nil {
		return
	}

	event := newAuditEvent(ctx, auditServiceName(s.name), name)
	event.Outcome = outcome
	event.Error = clip(errText, maxAuditErrorLen)
	event.DurationMS = time.Since(start).Milliseconds()
	event.ResultBytes = resultBytes

	event.ReadOnly = tool.readOnly()

	if args != nil {
		event.ArgsSHA256 = fingerprint(args)
		event.ArgsBytes = len(args)
	}

	s.audit(ctx, event)
}

// ── JSON-RPC wire types ────────────────────────────────────────────────────────

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type initializeResult struct {
	ProtocolVersion string             `json:"protocolVersion"`
	Capabilities    serverCapabilities `json:"capabilities"`
	ServerInfo      serverInfo         `json:"serverInfo"`
	Instructions    string             `json:"instructions,omitempty"`
}

type serverCapabilities struct {
	Tools     *toolsCapability     `json:"tools,omitempty"`
	Resources *resourcesCapability `json:"resources,omitempty"`
	Prompts   *promptsCapability   `json:"prompts,omitempty"`
	// Extensions declares the extensions the server supports, by identifier.
	Extensions map[string]any `json:"extensions,omitempty"`
}

type toolsCapability struct{}

type resourcesCapability struct{}

type promptsCapability struct{}

// serverInfo is the MCP Implementation object. title arrived in the
// 2025-06-18 spec, and description (to match the MCP registry's server.json),
// websiteUrl and icons in 2025-11-25; they are sent whenever set, whatever
// version was negotiated, and clients ignore fields they do not know.
// Omitted unless set.
type serverInfo struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
	WebsiteURL  string `json:"websiteUrl,omitempty"`
	Icons       []Icon `json:"icons,omitempty"`
}

type toolDefinition struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	InputSchema json.RawMessage  `json:"inputSchema"`
	Annotations *ToolAnnotations `json:"annotations,omitempty"`
	Meta        map[string]any   `json:"_meta,omitempty"`
}

type toolsListResult struct {
	ResultType string           `json:"resultType,omitempty"`
	Tools      []toolDefinition `json:"tools"`
	TTLMillis  int              `json:"ttlMs,omitempty"`
	CacheScope string           `json:"cacheScope,omitempty"`
}

type toolsCallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Meta      map[string]any  `json:"_meta,omitempty"`
	// RequestState and InputResponses come back on a 2026-07-28 retry after an
	// InputRequiredResult; they are read only for that revision.
	RequestState   json.RawMessage `json:"requestState,omitempty"`
	InputResponses json.RawMessage `json:"inputResponses,omitempty"`
}

type toolsCallResult struct {
	ResultType        string          `json:"resultType,omitempty"`
	Content           []Content       `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError,omitempty"`
}

// ── Response helpers ───────────────────────────────────────────────────────────

func writeResult(w http.ResponseWriter, id json.RawMessage, result any) {
	resp := jsonRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

func writeError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	// Legacy revisions return JSON-RPC errors with HTTP 200.
	writeErrorStatus(w, http.StatusOK, id, code, message, nil)
}

// writeErrorStatus writes a JSON-RPC error with an HTTP status; the stateless
// revisions use 400 and 404 for protocol errors.
func writeErrorStatus(w http.ResponseWriter, status int, id json.RawMessage, code int, message string, data any) {
	resp := jsonRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &jsonRPCError{Code: code, Message: message, Data: data},
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
}
