package mcp_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/navigacontentlab/dindenault/mcp"
)

const promptName = "similar_articles"

func similarPrompt() mcp.Prompt {
	return mcp.Prompt{
		Name:        promptName,
		Title:       "Similar articles",
		Description: "Find articles like a given one.",
		Arguments: []mcp.PromptArgument{
			{Name: "uuid", Description: "The article's uuid", Required: true},
			{Name: "days", Description: "How far back"},
		},
		Messages: func(ctx context.Context, args map[string]string) ([]mcp.PromptMessage, error) {
			text := "Find articles similar to " + args["uuid"]
			if d := args["days"]; d != "" {
				text += " from the last " + d + " days"
			}

			if auth := mcp.AuthorizationFromContext(ctx); auth != "" {
				text += " (as the caller)"
			}

			return []mcp.PromptMessage{mcp.UserMessage(text)}, nil
		},
	}
}

func promptServer() *mcp.Server {
	return mcp.NewServer("s", "1", echoTool()).WithPrompts(similarPrompt())
}

func rpcError(t *testing.T, server *mcp.Server, body string) map[string]any {
	t.Helper()

	errObj, ok := decodeResponse(t, post(t, server, body).Body)["error"].(map[string]any)
	require.True(t, ok, "expected an error for %s", body)

	return errObj
}

func TestPrompts_List(t *testing.T) {
	t.Parallel()

	res := result(t, promptServer(), `{"jsonrpc":"2.0","id":1,"method":"prompts/list","params":{}}`)

	assert.Equal(t, []any{map[string]any{
		"name":        promptName,
		"title":       "Similar articles",
		"description": "Find articles like a given one.",
		"arguments": []any{
			map[string]any{"name": "uuid", "description": "The article's uuid", "required": true},
			map[string]any{"name": "days", "description": "How far back"},
		},
	}}, res["prompts"])
}

func TestPrompts_Get(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"prompts/get","params":{"name":"similar_articles","arguments":{"uuid":"abc","days":"7"}}}`))
	req.Header.Set("Authorization", "Bearer user-token")

	rr := httptest.NewRecorder()
	promptServer().ServeHTTP(rr, req)

	res := decodeResponse(t, rr.Body)["result"].(map[string]any)
	assert.Equal(t, "Find articles like a given one.", res["description"])
	assert.Equal(t, []any{map[string]any{
		"role":    "user",
		"content": map[string]any{"type": "text", "text": "Find articles similar to abc from the last 7 days (as the caller)"},
	}}, res["messages"])
}

func TestPrompts_GetRefuses(t *testing.T) {
	t.Parallel()

	server := promptServer()

	assert.InDelta(t, -32602, rpcError(t, server,
		`{"jsonrpc":"2.0","id":1,"method":"prompts/get","params":{"name":"nope"}}`)["code"], 0)
	assert.InDelta(t, -32602, rpcError(t, server,
		`{"jsonrpc":"2.0","id":1,"method":"prompts/get","params":{"name":"similar_articles","arguments":{"days":"7"}}}`)["code"], 0)
}

func TestPrompts_HandlerErrorAndBadMessages(t *testing.T) {
	t.Parallel()

	failing := mcp.Prompt{Name: "fails", Messages: func(context.Context, map[string]string) ([]mcp.PromptMessage, error) {
		return nil, errors.New("boom")
	}}
	badRole := mcp.Prompt{Name: "bad_role", Messages: func(context.Context, map[string]string) ([]mcp.PromptMessage, error) {
		return []mcp.PromptMessage{{Role: "system", Content: mcp.TextContent("x")}}, nil
	}}
	server := mcp.NewServer("s", "1").WithPrompts(failing, badRole)

	for _, name := range []string{"fails", "bad_role"} {
		assert.InDelta(t, -32603, rpcError(t, server,
			`{"jsonrpc":"2.0","id":1,"method":"prompts/get","params":{"name":"`+name+`"}}`)["code"], 0, name)
	}
}

func TestPrompts_ModernListAndCapability(t *testing.T) {
	t.Parallel()

	rr := postModern(t, promptServer(), "prompts/list", "",
		`{"jsonrpc":"2.0","id":1,"method":"prompts/list","params":{`+modernMeta+`}}`, nil)
	require.Equal(t, http.StatusOK, rr.Code)

	res := decodeResponse(t, rr.Body)["result"].(map[string]any)
	assert.Equal(t, "complete", res["resultType"])
	assert.Equal(t, "public", res["cacheScope"])

	init := result(t, promptServer(), `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	assert.Equal(t, map[string]any{"tools": map[string]any{}, "prompts": map[string]any{}}, init["capabilities"])
}

func TestPrompts_NoneMeansMethodNotFound(t *testing.T) {
	t.Parallel()

	assert.InDelta(t, -32601, rpcError(t, mcp.NewServer("s", "1"),
		`{"jsonrpc":"2.0","id":1,"method":"prompts/list","params":{}}`)["code"], 0)
}

func TestWithPrompts_Panics(t *testing.T) {
	t.Parallel()

	assert.Panics(t, func() { mcp.NewServer("s", "1").WithPrompts(mcp.Prompt{Name: "x"}) })
	assert.Panics(t, func() { mcp.NewServer("s", "1").WithPrompts(similarPrompt(), similarPrompt()) })
}

// prompts/list is discovery; prompts/get may act as the user and needs a token.
func TestPrompts_AuthListPublicGetNeedsToken(t *testing.T) {
	t.Parallel()

	handler := mcp.AuthMiddleware(discardLogger(), invalidJWKS(), promptServer())

	for method, want := range map[string]int{"prompts/list": http.StatusOK, "prompts/get": http.StatusUnauthorized} {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":{"name":"similar_articles","arguments":{"uuid":"a"}}}`))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		assert.Equal(t, want, rr.Code, method)
	}
}
