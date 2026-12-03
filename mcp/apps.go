package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// MCP Apps (extension io.modelcontextprotocol/ui, SEP-1865) lets a tool
// point to an HTML page the host shows in a sandboxed iframe next to the
// tool's result. The page talks to the host over postMessage and can call
// the server's tools through it, with the user's own credentials; it never
// sees a token. Hosts without the extension ignore the link and show the
// tool's text result, so a tool with a UI must still return a full text
// result.

const (
	extensionUI = "io.modelcontextprotocol/ui"
	// UIMimeType is the MIME type of an MCP Apps HTML page.
	UIMimeType = "text/html;profile=mcp-app"
	uiScheme   = "ui://"
)

// Visibilities of a tool with a UI (ToolUI.Visibility).
const (
	// VisibilityModel lets the model see and call the tool.
	VisibilityModel = "model"
	// VisibilityApp lets the tool's app call it.
	VisibilityApp = "app"
)

// ToolUI links a tool to a UI resource. It is sent as the tool's _meta.ui in
// tools/list.
type ToolUI struct {
	// ResourceURI is the ui:// URI of a resource given to WithUIResources.
	ResourceURI string `json:"resourceUri,omitempty"`
	// Visibility says who may call the tool: VisibilityModel,
	// VisibilityApp or both. Empty means both. A tool only for its app
	// (VisibilityApp alone) is left out of the model's tool list by the
	// host; the server still answers it, so it must check what it is asked
	// like any other tool.
	Visibility []string `json:"visibility,omitempty"`
}

// UIResource is an HTML page a tool's UI points to.
type UIResource struct {
	// URI identifies the page and starts with ui://, e.g.
	// "ui://my-server/choices".
	URI string
	// Name is a short human-readable name.
	Name string
	// Description is optional.
	Description string
	// HTML is the whole page, a valid HTML5 document. Bundle its scripts
	// and styles in it: without CSP domains the host lets the page load
	// nothing from elsewhere.
	HTML string
	// CSP lists the outside origins the page needs. Nil means none, the
	// safest.
	CSP *UICSP
	// PrefersBorder asks the host for a border and background (true) or
	// none (false). Nil leaves it to the host.
	PrefersBorder *bool
	// Domain is an optional dedicated sandbox origin; its format is the
	// host's.
	Domain string
}

// UICSP is the outside origins a UI page may use. Each list is optional.
type UICSP struct {
	// ConnectDomains are origins for fetch, XHR and WebSocket.
	ConnectDomains []string `json:"connectDomains,omitempty"`
	// ResourceDomains are origins for images, scripts, styles, fonts and
	// media.
	ResourceDomains []string `json:"resourceDomains,omitempty"`
	// FrameDomains are origins for nested iframes.
	FrameDomains []string `json:"frameDomains,omitempty"`
	// BaseURIDomains are allowed base URIs.
	BaseURIDomains []string `json:"baseUriDomains,omitempty"`
}

type uiResourceMeta struct {
	CSP           *UICSP `json:"csp,omitempty"`
	PrefersBorder *bool  `json:"prefersBorder,omitempty"`
	Domain        string `json:"domain,omitempty"`
}

func (r *UIResource) meta() map[string]any {
	m := uiResourceMeta{CSP: r.CSP, PrefersBorder: r.PrefersBorder, Domain: r.Domain}
	if m == (uiResourceMeta{}) {
		return nil
	}

	return map[string]any{"ui": m}
}

// WithUIResources registers the HTML pages tools point to with ToolUI. They
// are served by resources/list and resources/read, and the server declares
// the io.modelcontextprotocol/ui extension. It returns s for chaining and
// must be called before the server starts handling requests.
//
// It panics on a URI that does not start with ui://, an empty name or page,
// a URI given twice or already a skill file's, and on a tool whose UI points
// to a resource that is not registered, so a mistake shows at start.
func (s *Server) WithUIResources(resources ...UIResource) *Server {
	if len(resources) == 0 {
		s.checkToolUIs()

		return s
	}

	if s.uiMap == nil {
		s.uiMap = make(map[string]*UIResource, len(resources))
	}

	for _, r := range resources {
		switch {
		case !strings.HasPrefix(r.URI, uiScheme) || len(r.URI) == len(uiScheme):
			panic(fmt.Sprintf("mcp: UI resource URI %q must start with %s", r.URI, uiScheme))
		case strings.TrimSpace(r.Name) == "":
			panic(fmt.Sprintf("mcp: UI resource %q has no name", r.URI))
		case strings.TrimSpace(r.HTML) == "":
			panic(fmt.Sprintf("mcp: UI resource %q has no HTML", r.URI))
		}

		if _, dup := s.uiMap[r.URI]; dup {
			panic(fmt.Sprintf("mcp: UI resource %q registered twice", r.URI))
		}

		s.uiResources = append(s.uiResources, r)
		s.uiMap[r.URI] = &s.uiResources[len(s.uiResources)-1]
	}

	// Pointers into the slice move when it grows: point them again.
	for i := range s.uiResources {
		s.uiMap[s.uiResources[i].URI] = &s.uiResources[i]
	}

	s.checkToolUIs()

	return s
}

// checkToolUIs panics when a tool's UI is malformed or points to a resource
// that is not registered.
func (s *Server) checkToolUIs() {
	for i := range s.tools {
		ui := s.tools[i].UI
		if ui == nil {
			continue
		}

		if _, ok := s.uiMap[ui.ResourceURI]; !ok {
			panic(fmt.Sprintf("mcp: tool %q points to UI resource %q, which is not registered with WithUIResources",
				s.tools[i].Name, ui.ResourceURI))
		}

		for _, v := range ui.Visibility {
			if v != VisibilityModel && v != VisibilityApp {
				panic(fmt.Sprintf("mcp: tool %q has visibility %q; use VisibilityModel or VisibilityApp", s.tools[i].Name, v))
			}
		}
	}
}

// toolMeta is the tool's _meta in tools/list, nil without a UI.
func toolMeta(t *Tool) map[string]any {
	if t.UI == nil {
		return nil
	}

	return map[string]any{"ui": t.UI}
}

// structuredContent returns a Handler's JSON as the result's
// structuredContent when the tool has a UI and the JSON is an object: an app
// reads the result there, and it stays out of the model's context. Anything
// else gives nil.
func structuredContent(t *Tool, content []Content) json.RawMessage {
	if t.UI == nil || t.Handler == nil || t.ContentHandler != nil || len(content) != 1 {
		return nil
	}

	raw := bytes.TrimSpace([]byte(content[0].text))
	if len(raw) == 0 || raw[0] != '{' || !json.Valid(raw) {
		return nil
	}

	return raw
}

// clientSupportsUI reports whether 2026-07-28 client capabilities declare
// the MCP Apps extension with its HTML MIME type.
func clientSupportsUI(meta map[string]any) bool {
	caps, _ := meta[metaClientCapabilities].(map[string]any)
	exts, _ := caps["extensions"].(map[string]any)
	ui, _ := exts[extensionUI].(map[string]any)
	types, _ := ui["mimeTypes"].([]any)

	return slices.Contains(types, any(UIMimeType))
}

// uiResourceDefinitions are the UI resources for resources/list.
func (s *Server) uiResourceDefinitions() []resourceDefinition {
	defs := make([]resourceDefinition, 0, len(s.uiResources))
	for _, r := range s.uiResources {
		defs = append(defs, resourceDefinition{
			URI: r.URI, Name: r.Name, Description: r.Description, MimeType: UIMimeType, Size: len(r.HTML),
		})
	}

	return defs
}

// uiResourceContents is the resources/read contents of uri, or false.
func (s *Server) uiResourceContents(uri string) (resourceContents, bool) {
	r, ok := s.uiMap[uri]
	if !ok {
		return resourceContents{}, false
	}

	html := r.HTML

	return resourceContents{URI: r.URI, MimeType: UIMimeType, Text: &html, Meta: r.meta()}, true
}
