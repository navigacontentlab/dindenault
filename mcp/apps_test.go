package mcp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/navigacontentlab/dindenault/mcp"
)

const (
	choicesURI  = "ui://test/choices"
	choicesHTML = "<!DOCTYPE html><html><body>Choose</body></html>"
	pickTool    = "pick"
)

func choicesPage() mcp.UIResource {
	border := true

	return mcp.UIResource{
		URI: choicesURI, Name: "choices", Description: "Pick among options", HTML: choicesHTML,
		CSP:           &mcp.UICSP{ResourceDomains: []string{"https://cdn.example.com"}},
		PrefersBorder: &border,
	}
}

// uiTool returns {"options":[...]} as JSON, or out when it is set.
func uiTool(out string, seen *mcp.Input) mcp.Tool {
	return mcp.Tool{
		Name:        pickTool,
		Description: "Pick an option",
		UI:          &mcp.ToolUI{ResourceURI: choicesURI, Visibility: []string{mcp.VisibilityModel, mcp.VisibilityApp}},
		Handler: func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
			if seen != nil {
				*seen = mcp.InputFromContext(ctx)
			}

			if out != "" {
				return json.RawMessage(out), nil
			}

			return json.RawMessage(`{"options":["a","b"]}`), nil
		},
	}
}

func appServer(tools ...mcp.Tool) *mcp.Server {
	return mcp.NewServer("s", "1", tools...).WithAuditSink(mcp.DisableAudit).WithUIResources(choicesPage())
}

func TestApps_ToolsListHasUIMeta(t *testing.T) {
	t.Parallel()

	res := result(t, appServer(uiTool("", nil), echoTool()), `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)

	tools := map[string]map[string]any{}
	for _, raw := range res["tools"].([]any) {
		tool := raw.(map[string]any)
		tools[tool["name"].(string)] = tool
	}

	assert.Equal(t, map[string]any{"ui": map[string]any{
		"resourceUri": choicesURI, "visibility": []any{"model", "app"},
	}}, tools[pickTool]["_meta"])
	assert.NotContains(t, tools["echo"], "_meta")
}

func TestApps_ResourcesListAndRead(t *testing.T) {
	t.Parallel()

	skills, err := mcp.ParseSkills(skillFS())
	require.NoError(t, err)

	server := appServer(uiTool("", nil)).WithSkills(skills)

	list := result(t, server, `{"jsonrpc":"2.0","id":1,"method":"resources/list","params":{}}`)
	assert.Contains(t, list["resources"], map[string]any{
		"uri": choicesURI, "name": "choices", "description": "Pick among options",
		"mimeType": mcp.UIMimeType, "size": float64(len(choicesHTML)),
	})
	assert.Len(t, list["resources"], 4, "three skill files and one page")

	read := result(t, server, `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"`+choicesURI+`"}}`)
	assert.Equal(t, []any{map[string]any{
		"uri": choicesURI, "mimeType": "text/html;profile=mcp-app", "text": choicesHTML,
		"_meta": map[string]any{"ui": map[string]any{
			"csp":           map[string]any{"resourceDomains": []any{"https://cdn.example.com"}},
			"prefersBorder": true,
		}},
	}}, read["contents"])

	skill := result(t, server, `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"`+skillMDURI+`"}}`)
	assert.Equal(t, skillMD, skill["contents"].([]any)[0].(map[string]any)["text"], "skill files are still served")

	resp := decodeResponse(t, post(t, server,
		`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"ui://test/nope"}}`).Body)
	assert.InDelta(t, -32602, resp["error"].(map[string]any)["code"], 0)
}

func TestApps_PageWithoutMetaHasNone(t *testing.T) {
	t.Parallel()

	server := mcp.NewServer("s", "1").WithUIResources(mcp.UIResource{URI: choicesURI, Name: "choices", HTML: choicesHTML})

	read := result(t, server, `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"`+choicesURI+`"}}`)
	assert.NotContains(t, read["contents"].([]any)[0], "_meta")
}

func TestApps_DeclaredInCapabilities(t *testing.T) {
	t.Parallel()

	init := result(t, appServer(uiTool("", nil)), `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	assert.Equal(t, map[string]any{
		"tools":      map[string]any{},
		"resources":  map[string]any{},
		"extensions": map[string]any{"io.modelcontextprotocol/ui": map[string]any{}},
	}, init["capabilities"])

	skills, err := mcp.ParseSkills(skillFS())
	require.NoError(t, err)

	init = result(t, appServer(uiTool("", nil)).WithSkills(skills), `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	assert.Equal(t, map[string]any{
		"io.modelcontextprotocol/ui":     map[string]any{},
		"io.modelcontextprotocol/skills": map[string]any{},
	}, init["capabilities"].(map[string]any)["extensions"])
}

func TestApps_StructuredContentOnlyForUIObjects(t *testing.T) {
	t.Parallel()

	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"pick","arguments":{}}}`

	res := result(t, appServer(uiTool("", nil)), call)
	assert.Equal(t, map[string]any{"options": []any{"a", "b"}}, res["structuredContent"])
	assert.Equal(t, `{"options":["a","b"]}`, res["content"].([]any)[0].(map[string]any)["text"], "the text stays for hosts without apps")

	res = result(t, appServer(uiTool(`["a","b"]`, nil)), call)
	assert.NotContains(t, res, "structuredContent", "only a JSON object is structured content")

	res = result(t, appServer(echoTool()), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"message":"hi"}}}`)
	assert.NotContains(t, res, "structuredContent", "a tool without a UI is unchanged")
}

func callPick(t *testing.T, server *mcp.Server, caps string) {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"pick","arguments":{},`+
			`"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":`+caps+`}}}`))
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", pickTool)

	rr := httptest.NewRecorder()
	server.ServeHTTP(rr, req)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
}

func TestApps_SupportsUIFromClientCapabilities(t *testing.T) {
	t.Parallel()

	for caps, want := range map[string]bool{
		`{"extensions":{"io.modelcontextprotocol/ui":{"mimeTypes":["text/html;profile=mcp-app"]}}}`: true,
		`{"extensions":{"io.modelcontextprotocol/ui":{"mimeTypes":["text/plain"]}}}`:                false,
		`{"extensions":{"io.modelcontextprotocol/ui":{}}}`:                                          false,
		`{}`: false,
	} {
		var seen mcp.Input

		callPick(t, appServer(uiTool("", &seen)), caps)
		assert.Equal(t, want, seen.SupportsUI(), caps)
	}

	var seen mcp.Input

	result(t, appServer(uiTool("", &seen)), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"pick","arguments":{}}}`)
	assert.False(t, seen.SupportsUI(), "an initialize-based request carries no client capabilities")
}

func TestWithUIResources_Refuses(t *testing.T) {
	t.Parallel()

	page := choicesPage()

	for name, f := range map[string]func(){
		"not ui://": func() {
			mcp.NewServer("s", "1").WithUIResources(mcp.UIResource{URI: "https://x", Name: "x", HTML: choicesHTML})
		},
		"bare scheme": func() {
			mcp.NewServer("s", "1").WithUIResources(mcp.UIResource{URI: "ui://", Name: "x", HTML: choicesHTML})
		},
		"no name":      func() { mcp.NewServer("s", "1").WithUIResources(mcp.UIResource{URI: choicesURI, HTML: choicesHTML}) },
		"no HTML":      func() { mcp.NewServer("s", "1").WithUIResources(mcp.UIResource{URI: choicesURI, Name: "x"}) },
		"twice":        func() { mcp.NewServer("s", "1").WithUIResources(page, page) },
		"twice, calls": func() { mcp.NewServer("s", "1").WithUIResources(page).WithUIResources(page) },
		"tool points nowhere": func() {
			mcp.NewServer("s", "1", mcp.Tool{Name: "t", UI: &mcp.ToolUI{ResourceURI: "ui://test/nope"}}).WithUIResources(page)
		},
		"tool points nowhere, no pages": func() {
			mcp.NewServer("s", "1", mcp.Tool{Name: "t", UI: &mcp.ToolUI{ResourceURI: choicesURI}}).WithUIResources()
		},
		"bad visibility": func() {
			mcp.NewServer("s", "1", mcp.Tool{Name: "t", UI: &mcp.ToolUI{ResourceURI: choicesURI, Visibility: []string{"user"}}}).
				WithUIResources(page)
		},
	} {
		assert.Panics(t, f, name)
	}

	assert.NotPanics(t, func() { mcp.NewServer("s", "1", echoTool()).WithUIResources() })
}

func TestApps_ResourcesExemptFromAuthLikeSkills(t *testing.T) {
	t.Parallel()

	h := mcp.AuthMiddleware(discardLogger(), invalidJWKS(), appServer(uiTool("", nil)))

	req := httptest.NewRequest(http.MethodPost, "/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"`+choicesURI+`"}}`))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusOK, rr.Code, "the page carries no user data")

	req = httptest.NewRequest(http.MethodPost, "/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"pick","arguments":{}}}`))
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusUnauthorized, rr.Code, "its data comes from tools, which need a token")
}
