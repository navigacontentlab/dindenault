package mcp_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/navigacontentlab/dindenault/mcp"
)

const (
	skillMD = "---\nname: archive-search\ndescription: Search the archive by tag, category and place.\n" +
		"license: MIT\nmetadata:\n  owner: news\n---\n\n# Archive search\n\nRead `references/fields.md`.\n"
	fieldsMD     = "# Fields\n\nTags are persons, topics and organisations.\n"
	skillMDURI   = "skill://archive-search/SKILL.md"
	fieldsMDURI  = "skill://archive-search/references/fields.md"
	logoURI      = "skill://archive-search/logo.png"
	skillsList   = "skills/list"
	skillsGet    = "skills/get"
	resourceRead = "resources/read"
)

var logo = []byte{0x89, 'P', 'N', 'G', 0xff, 0x00}

func skillFS() fstest.MapFS {
	return fstest.MapFS{
		"README.md":                           {Data: []byte("not a skill")},
		"archive-search/SKILL.md":             {Data: []byte(skillMD)},
		"archive-search/references/fields.md": {Data: []byte(fieldsMD)},
		"archive-search/logo.png":             {Data: logo},
	}
}

func skillServer(t *testing.T) *mcp.Server {
	t.Helper()

	skills, err := mcp.ParseSkills(skillFS())
	require.NoError(t, err)

	return mcp.NewServer("s", "1", echoTool()).WithSkills(skills)
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)

	return "sha256:" + hex.EncodeToString(sum[:])
}

func result(t *testing.T, server *mcp.Server, body string) map[string]any {
	t.Helper()

	res, ok := decodeResponse(t, post(t, server, body).Body)["result"].(map[string]any)
	require.True(t, ok, "expected a result")

	return res
}

func TestSkills_List(t *testing.T) {
	t.Parallel()

	res := result(t, skillServer(t), `{"jsonrpc":"2.0","id":1,"method":"skills/list","params":{}}`)

	assert.Equal(t, []any{map[string]any{
		"uri": skillMDURI,
		"frontmatter": map[string]any{
			"name":        "archive-search",
			"description": "Search the archive by tag, category and place.",
			"license":     "MIT",
			"metadata":    map[string]any{"owner": "news"},
		},
		"resources": []any{
			map[string]any{"uri": skillMDURI, "digest": digest([]byte(skillMD)), "size": float64(len(skillMD))},
			map[string]any{"uri": logoURI, "digest": digest(logo), "size": float64(len(logo))},
			map[string]any{"uri": fieldsMDURI, "digest": digest([]byte(fieldsMD)), "size": float64(len(fieldsMD))},
		},
	}}, res["skills"])
	assert.NotContains(t, res, "ttlMs", "the cache fields belong to the stateless revision")
}

func TestSkills_ModernListHasCacheFields(t *testing.T) {
	t.Parallel()

	rr := postModern(t, skillServer(t), skillsList, "",
		`{"jsonrpc":"2.0","id":1,"method":"skills/list","params":{`+modernMeta+`}}`, nil)
	require.Equal(t, http.StatusOK, rr.Code)

	res := decodeResponse(t, rr.Body)["result"].(map[string]any)
	assert.Equal(t, "complete", res["resultType"])
	assert.Equal(t, "public", res["cacheScope"])
	assert.Positive(t, res["ttlMs"])
	assert.Len(t, res["skills"], 1)
}

func TestSkills_Get(t *testing.T) {
	t.Parallel()

	server := skillServer(t)

	res := result(t, server, `{"jsonrpc":"2.0","id":1,"method":"skills/get","params":{"uri":"`+skillMDURI+`"}}`)
	skill, ok := res["skill"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, skillMDURI, skill["uri"])

	for _, uri := range []string{fieldsMDURI, "skill://other/SKILL.md", ""} {
		resp := decodeResponse(t, post(t, server, `{"jsonrpc":"2.0","id":2,"method":"skills/get","params":{"uri":"`+uri+`"}}`).Body)
		errObj, ok := resp["error"].(map[string]any)
		require.True(t, ok, "%q: expected an error", uri)
		assert.InDelta(t, -32602, errObj["code"], 0, "%q", uri)
	}
}

func TestSkills_ReadTextAndBinary(t *testing.T) {
	t.Parallel()

	server := skillServer(t)

	res := result(t, server, `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"`+fieldsMDURI+`"}}`)
	assert.Equal(t, []any{map[string]any{"uri": fieldsMDURI, "mimeType": "text/markdown", "text": fieldsMD}}, res["contents"])

	res = result(t, server, `{"jsonrpc":"2.0","id":2,"method":"resources/read","params":{"uri":"`+logoURI+`"}}`)
	assert.Equal(t, []any{map[string]any{
		"uri": logoURI, "mimeType": "image/png", "blob": base64.StdEncoding.EncodeToString(logo),
	}}, res["contents"])

	resp := decodeResponse(t, post(t, server, `{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"skill://archive-search/nope.md"}}`).Body)
	assert.Contains(t, resp, "error")
}

func TestSkills_ResourcesList(t *testing.T) {
	t.Parallel()

	res := result(t, skillServer(t), `{"jsonrpc":"2.0","id":1,"method":"resources/list","params":{}}`)

	resources, ok := res["resources"].([]any)
	require.True(t, ok)
	require.Len(t, resources, 3)

	main := resources[0].(map[string]any)
	assert.Equal(t, skillMDURI, main["uri"])
	assert.Equal(t, "Search the archive by tag, category and place.", main["description"])
}

func TestSkills_DeclaredInCapabilities(t *testing.T) {
	t.Parallel()

	want := map[string]any{
		"tools":      map[string]any{},
		"resources":  map[string]any{},
		"extensions": map[string]any{"io.modelcontextprotocol/skills": map[string]any{}},
	}

	init := result(t, skillServer(t), `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	assert.Equal(t, want, init["capabilities"])

	rr := postModern(t, skillServer(t), "server/discover", "",
		`{"jsonrpc":"2.0","id":"d1","method":"server/discover","params":{`+modernMeta+`}}`, nil)
	assert.Equal(t, want, decodeResponse(t, rr.Body)["result"].(map[string]any)["capabilities"])
}

func TestSkills_NoneMeansNoMethods(t *testing.T) {
	t.Parallel()

	server := mcp.NewServer("s", "1", echoTool()).WithSkills(mcp.Skills{})

	init := result(t, server, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	assert.Equal(t, map[string]any{"tools": map[string]any{}}, init["capabilities"])

	for _, method := range []string{skillsList, skillsGet, "resources/list", resourceRead} {
		resp := decodeResponse(t, post(t, server, `{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":{}}`).Body)
		errObj, ok := resp["error"].(map[string]any)
		require.True(t, ok, method)
		assert.InDelta(t, -32601, errObj["code"], 0, method)
	}
}

func TestParseSkills_Refuses(t *testing.T) {
	t.Parallel()

	for name, files := range map[string]fstest.MapFS{
		"no SKILL.md":         {"a-skill/notes.md": {Data: []byte("x")}},
		"no frontmatter":      {"a-skill/SKILL.md": {Data: []byte("# A skill\n")}},
		"unclosed":            {"a-skill/SKILL.md": {Data: []byte("---\nname: a-skill\ndescription: d\n")}},
		"name differs":        {"a-skill/SKILL.md": {Data: []byte("---\nname: other\ndescription: d\n---\n")}},
		"no description":      {"a-skill/SKILL.md": {Data: []byte("---\nname: a-skill\n---\n")}},
		"bad directory name":  {"A_Skill/SKILL.md": {Data: []byte("---\nname: A_Skill\ndescription: d\n---\n")}},
		"double hyphen":       {"a--skill/SKILL.md": {Data: []byte("---\nname: a--skill\ndescription: d\n---\n")}},
		"frontmatter not map": {"a-skill/SKILL.md": {Data: []byte("---\n- a\n---\n")}},
	} {
		_, err := mcp.ParseSkills(files)
		assert.Error(t, err, name)
	}

	assert.Panics(t, func() { mcp.MustParseSkills(fstest.MapFS{"x/SKILL.md": {Data: []byte("no")}}) })
}

func TestParseSkills_FrontmatterAtEndOfFileAndCRLF(t *testing.T) {
	t.Parallel()

	skills, err := mcp.ParseSkills(fstest.MapFS{
		"a-skill/SKILL.md": {Data: []byte("---\r\nname: a-skill\r\ndescription: d\r\n---")},
	})
	require.NoError(t, err)
	assert.Equal(t, 1, skills.Len())
}

// Skills are discovery: without WithChallenge, AuthMiddleware lets their
// methods through without a token, like tools/list.
func TestSkills_ExemptFromAuthLikeToolsList(t *testing.T) {
	t.Parallel()

	handler := mcp.AuthMiddleware(discardLogger(), invalidJWKS(), skillServer(t))

	for _, method := range []string{skillsList, skillsGet, "resources/list", resourceRead} {
		req := httptest.NewRequest(http.MethodPost, "/mcp",
			strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":{"uri":"`+skillMDURI+`"}}`))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, method)
	}

	req := httptest.NewRequest(http.MethodPost, "/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo"}}`))
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusUnauthorized, rr.Code, "a tool call still needs a token")
}
