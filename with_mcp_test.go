package dindenault_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/navigacontentlab/dindenault"
	"github.com/navigacontentlab/dindenault/mcp"
)

func noopTool() mcp.Tool {
	return mcp.Tool{
		Name: "noop",
		Handler: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{}`), nil
		},
	}
}

func initializeInfo(t *testing.T, app *dindenault.App) map[string]any {
	t.Helper()

	regs := app.Registrations()
	require.Len(t, regs, 1)

	req := httptest.NewRequest(http.MethodPost, "/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	rr := httptest.NewRecorder()
	regs[0].Handler.ServeHTTP(rr, req)

	var resp struct {
		Result struct {
			ServerInfo map[string]any `json:"serverInfo"`
		} `json:"result"`
	}

	require.NoError(t, json.NewDecoder(rr.Body).Decode(&resp))

	return resp.Result.ServerInfo
}

func TestWithMCP_DefaultServerInfo(t *testing.T) {
	app := dindenault.New(slog.Default(), dindenault.WithMCP("/mcp", noopTool()))

	assert.Equal(t, map[string]any{"name": "dindenault", "version": "1.0.0"}, initializeInfo(t, app))
}

func TestWithMCPServerInfo_AppliesWhateverTheOptionOrder(t *testing.T) {
	info := mcp.ServerInfo{Name: "my-service", Version: "2.1.0", Description: "Search and edit my content"}
	want := map[string]any{"name": "my-service", "version": "2.1.0", "description": "Search and edit my content"}

	before := dindenault.New(slog.Default(),
		dindenault.WithMCPServerInfo(info),
		dindenault.WithMCP("/mcp", noopTool()),
	)
	after := dindenault.New(slog.Default(),
		dindenault.WithMCP("/mcp", noopTool()),
		dindenault.WithMCPServerInfo(info),
	)

	assert.Equal(t, want, initializeInfo(t, before))
	assert.Equal(t, want, initializeInfo(t, after))
}

func TestWithMCPServerInfo_PartialInfoKeepsDefaults(t *testing.T) {
	app := dindenault.New(slog.Default(),
		dindenault.WithMCP("/mcp", noopTool()),
		dindenault.WithMCPServerInfo(mcp.ServerInfo{Description: "only this"}),
	)

	assert.Equal(t, map[string]any{"name": "dindenault", "version": "1.0.0", "description": "only this"}, initializeInfo(t, app))
}

func TestWithMCPServerInfo_AppliesToWithMCPAuth(t *testing.T) {
	var events []mcp.AuditEvent

	previous := mcp.DefaultAuditSink
	mcp.DefaultAuditSink = func(_ context.Context, e mcp.AuditEvent) { events = append(events, e) }

	t.Cleanup(func() { mcp.DefaultAuditSink = previous })

	app := dindenault.New(slog.Default(),
		dindenault.WithMCPAuth("/mcp", slog.Default(), "https://imas.example.com", nil, noopTool()),
		dindenault.WithMCPServerInfo(mcp.ServerInfo{Name: "my-service", Version: "2.1.0"}),
	)

	require.Len(t, app.Registrations(), 1)

	// A tools/call without a token is rejected by the auth middleware, which
	// audits it with the name of the server it wraps. That name only reaches
	// the audit event if WithMCPServerInfo got through to the inner server.
	req := httptest.NewRequest(http.MethodPost, "/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"noop"}}`))
	rr := httptest.NewRecorder()
	app.Registrations()[0].Handler.ServeHTTP(rr, req)

	assert.Equal(t, http.StatusUnauthorized, rr.Code)
	require.Len(t, events, 1)
	assert.Equal(t, "my-service", events[0].Service)
}

// canElicit reports what a tool sees for a 2026-07-28 client that declared
// elicitation.
func canElicit(t *testing.T, opts ...dindenault.Option) bool {
	t.Helper()

	var seen mcp.Input

	tool := mcp.Tool{Name: "ask", Handler: func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
		seen = mcp.InputFromContext(ctx)

		return json.RawMessage(`{}`), nil
	}}

	app := dindenault.New(slog.Default(), append(opts, dindenault.WithMCP("/mcp", tool))...)

	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call",`+
		`"params":{"name":"ask","arguments":{},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28",`+
		`"io.modelcontextprotocol/clientCapabilities":{"elicitation":{}}}}}`))
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "ask")

	rr := httptest.NewRecorder()
	app.Registrations()[0].Handler.ServeHTTP(rr, req)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	return seen.CanElicit()
}

func TestWithMCPInputRequired(t *testing.T) {
	key := []byte(strings.Repeat("k", 32))

	assert.False(t, canElicit(t))
	assert.True(t, canElicit(t, dindenault.WithMCPInputRequired(key, 0)))
}

func TestWithMCPSkillsAndPrompts_DeclaredWhateverTheOptionOrder(t *testing.T) {
	skills := mcp.MustParseSkills(fstest.MapFS{
		"a-skill/SKILL.md": {Data: []byte("---\nname: a-skill\ndescription: Does a thing.\n---\n")},
	})
	prompt := mcp.Prompt{Name: "p", Messages: func(context.Context, map[string]string) ([]mcp.PromptMessage, error) {
		return []mcp.PromptMessage{mcp.UserMessage("hi")}, nil
	}}

	app := dindenault.New(slog.Default(),
		dindenault.WithMCPSkills(skills),
		dindenault.WithMCP("/mcp", noopTool()),
		dindenault.WithMCPPrompts(prompt),
	)

	req := httptest.NewRequest(http.MethodPost, "/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	rr := httptest.NewRecorder()
	app.Registrations()[0].Handler.ServeHTTP(rr, req)

	var resp struct {
		Result struct {
			Capabilities map[string]any `json:"capabilities"`
		} `json:"result"`
	}

	require.NoError(t, json.NewDecoder(rr.Body).Decode(&resp))
	assert.Contains(t, resp.Result.Capabilities, "prompts")
	assert.Contains(t, resp.Result.Capabilities, "resources")
	assert.Contains(t, resp.Result.Capabilities, "extensions")
}

func TestWithMCPUIResources_ServedWhateverTheOptionOrder(t *testing.T) {
	const uri = "ui://test/page"

	tool := noopTool()
	tool.UI = &mcp.ToolUI{ResourceURI: uri}

	app := dindenault.New(slog.Default(),
		dindenault.WithMCP("/mcp", tool),
		dindenault.WithMCPUIResources(mcp.UIResource{URI: uri, Name: "page", HTML: "<!DOCTYPE html><html></html>"}),
	)

	req := httptest.NewRequest(http.MethodPost, "/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	rr := httptest.NewRecorder()
	app.Registrations()[0].Handler.ServeHTTP(rr, req)

	var resp struct {
		Result struct {
			Capabilities struct {
				Extensions map[string]any `json:"extensions"`
			} `json:"capabilities"`
		} `json:"result"`
	}

	require.NoError(t, json.NewDecoder(rr.Body).Decode(&resp))
	assert.Contains(t, resp.Result.Capabilities.Extensions, "io.modelcontextprotocol/ui")
}

func TestWithMCPUIResources_ToolPointingNowherePanics(t *testing.T) {
	tool := noopTool()
	tool.UI = &mcp.ToolUI{ResourceURI: "ui://test/missing"}

	assert.Panics(t, func() { dindenault.New(slog.Default(), dindenault.WithMCP("/mcp", tool)) })
}
