package mcp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// Skills over MCP (extension io.modelcontextprotocol/skills, SEP-2640): a
// server serves Agent Skills (https://agentskills.io/specification), each a
// directory with a SKILL.md and optional supporting files. Hosts list them
// with skills/list, confirm one with skills/get, and read its files with
// resources/read. The model picks a skill by its name and description and the
// host loads it only when needed, so a skill can explain a workflow across
// several tools without making every tool description longer.

const (
	methodSkillsList    = "skills/list"
	methodSkillsGet     = "skills/get"
	methodResourcesList = "resources/list"
	methodResourcesRead = "resources/read"

	extensionSkills = "io.modelcontextprotocol/skills"
	skillFileName   = "SKILL.md"
	skillScheme     = "skill://"

	// The per-skill limits every conforming host accepts.
	maxSkillFiles = 512
	maxSkillBytes = 16 << 20

	maxSkillNameLen        = 64
	maxSkillDescriptionLen = 1024
)

// skillNamePattern is the Agent Skills naming rule: lowercase letters, digits
// and single hyphens, not starting or ending with a hyphen.
var skillNamePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Skills is a fixed set of Agent Skills for a Server to serve, read once by
// ParseSkills. The zero value has no skills.
type Skills struct {
	entries []skillEntry
	byURI   map[string]int
	files   map[string]skillFile
	// order is every file URI, sorted, for resources/list.
	order []string
}

type skillEntry struct {
	URI         string          `json:"uri"`
	Frontmatter map[string]any  `json:"frontmatter"`
	Resources   []skillResource `json:"resources"`
}

type skillResource struct {
	URI    string `json:"uri"`
	Digest string `json:"digest"`
	Size   int    `json:"size"`
}

type skillFile struct {
	data     []byte
	mimeType string
	name     string
	// description is set on a SKILL.md, from its frontmatter.
	description string
}

// Len returns the number of skills.
func (s Skills) Len() int { return len(s.entries) }

// ParseSkills reads the skills in fsys: every top-level directory is one
// skill and must hold a SKILL.md whose frontmatter has a name equal to the
// directory's name and a description. Files at the top level are ignored.
// Every file under a skill's directory is served as part of it, so keep only
// what the model may read there. An embed.FS is the usual source:
//
//	//go:embed skills
//	var skillFiles embed.FS
//
//	sub, _ := fs.Sub(skillFiles, "skills")
//	skills, err := mcp.ParseSkills(sub)
func ParseSkills(fsys fs.FS) (Skills, error) {
	dirs, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return Skills{}, fmt.Errorf("read skills: %w", err)
	}

	out := Skills{byURI: map[string]int{}, files: map[string]skillFile{}}

	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}

		if err := out.add(fsys, d.Name()); err != nil {
			return Skills{}, fmt.Errorf("skill %s: %w", d.Name(), err)
		}
	}

	sort.Strings(out.order)

	return out, nil
}

// MustParseSkills is ParseSkills for skills embedded in the binary, which
// are either right or a programming error. It panics on an error.
func MustParseSkills(fsys fs.FS) Skills {
	s, err := ParseSkills(fsys)
	if err != nil {
		panic(err)
	}

	return s
}

func (s *Skills) add(fsys fs.FS, dir string) error {
	if !skillNamePattern.MatchString(dir) || len(dir) > maxSkillNameLen {
		return errors.New("the directory name is not a valid skill name (lowercase letters, digits and hyphens)")
	}

	var (
		resources []skillResource
		files     = map[string]skillFile{}
		total     int
	)

	err := fs.WalkDir(fsys, dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return fmt.Errorf("read %s: %w", p, err)
		}

		total += len(data)
		sum := sha256.Sum256(data)
		uri := skillScheme + p

		resources = append(resources, skillResource{URI: uri, Digest: "sha256:" + hex.EncodeToString(sum[:]), Size: len(data)})
		files[uri] = skillFile{data: data, mimeType: mimeTypeOf(p), name: path.Base(p)}

		return nil
	})
	if err != nil {
		return fmt.Errorf("walk: %w", err)
	}

	if len(resources) > maxSkillFiles || total > maxSkillBytes {
		return fmt.Errorf("%d files and %d bytes; hosts need accept only %d files and %d bytes", len(resources), total, maxSkillFiles, maxSkillBytes)
	}

	uri := skillScheme + dir + "/" + skillFileName

	main, ok := files[uri]
	if !ok {
		return errors.New("no " + skillFileName)
	}

	front, err := parseFrontmatter(main.data)
	if err != nil {
		return err
	}

	if name, _ := front["name"].(string); name != dir {
		return fmt.Errorf("frontmatter name %q must equal the directory name", front["name"])
	}

	desc, _ := front["description"].(string)
	if strings.TrimSpace(desc) == "" || len(desc) > maxSkillDescriptionLen {
		return fmt.Errorf("frontmatter needs a description of 1 to %d characters", maxSkillDescriptionLen)
	}

	main.description = desc
	files[uri] = main

	// SKILL.md first, the rest in path order.
	sort.Slice(resources, func(i, j int) bool {
		if (resources[i].URI == uri) != (resources[j].URI == uri) {
			return resources[i].URI == uri
		}

		return resources[i].URI < resources[j].URI
	})

	s.byURI[uri] = len(s.entries)
	s.entries = append(s.entries, skillEntry{URI: uri, Frontmatter: front, Resources: resources})

	for u, f := range files {
		s.files[u] = f
		s.order = append(s.order, u)
	}

	return nil
}

// parseFrontmatter returns the YAML frontmatter at the start of a SKILL.md
// as a JSON object, every field as the author wrote it.
func parseFrontmatter(data []byte) (map[string]any, error) {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")

	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return nil, errors.New(skillFileName + " must begin with YAML frontmatter (---)")
	}

	end := strings.Index(rest, "\n---\n")
	if end < 0 {
		if !strings.HasSuffix(rest, "\n---") {
			return nil, errors.New(skillFileName + " frontmatter has no closing ---")
		}

		end = len(rest) - len("\n---")
	}

	var front map[string]any
	if err := yaml.Unmarshal([]byte(rest[:end]), &front); err != nil {
		return nil, fmt.Errorf("%s frontmatter: %w", skillFileName, err)
	}

	// Round-trip through JSON so what skills/list sends is exactly what a
	// host gets when it parses the file and compares the fields.
	raw, err := json.Marshal(front)
	if err != nil {
		return nil, fmt.Errorf("%s frontmatter is not JSON-representable: %w", skillFileName, err)
	}

	front = nil
	if err := json.Unmarshal(raw, &front); err != nil {
		return nil, fmt.Errorf("%s frontmatter: %w", skillFileName, err)
	}

	return front, nil
}

func mimeTypeOf(p string) string {
	switch ext := strings.ToLower(path.Ext(p)); ext {
	case ".md", ".markdown":
		return "text/markdown"
	case ".yaml", ".yml":
		return "application/yaml"
	default:
		if t := mime.TypeByExtension(ext); t != "" {
			return t
		}

		return "application/octet-stream"
	}
}

// isText reports whether a file goes out as text rather than base64.
func (f skillFile) isText() bool {
	t := f.mimeType
	textual := strings.HasPrefix(t, "text/") || strings.Contains(t, "json") || strings.Contains(t, "yaml") ||
		strings.Contains(t, "xml") || strings.Contains(t, "javascript")

	return textual && utf8.Valid(f.data)
}

// WithSkills makes the server serve skills: it declares the resources
// capability and the io.modelcontextprotocol/skills extension, answers
// skills/list and skills/get, and serves the skills' files through
// resources/list and resources/read. It returns s for chaining and must be
// called before the server starts handling requests.
//
// The extension is specified against the stateless 2026-07-28 revision. The
// methods are answered on the initialize-based revisions too, where a client
// that knows the extension can use them and others see the files as plain
// resources. A server's instructions may name a skill's URI
// (skill://<name>/SKILL.md) so the model can ask for it.
func (s *Server) WithSkills(skills Skills) *Server {
	if skills.Len() > 0 {
		s.skills = &skills
	}

	return s
}

// capabilities returns what the server declares in initialize and
// server/discover.
func (s *Server) capabilities() serverCapabilities {
	caps := serverCapabilities{Tools: &toolsCapability{}}
	if len(s.prompts) > 0 {
		caps.Prompts = &promptsCapability{}
	}

	if s.skills != nil || len(s.uiResources) > 0 {
		caps.Resources = &resourcesCapability{}
		caps.Extensions = map[string]any{}
	}

	if s.skills != nil {
		caps.Extensions[extensionSkills] = struct{}{}
	}

	if len(s.uiResources) > 0 {
		caps.Extensions[extensionUI] = struct{}{}
	}

	return caps
}

type skillsListResult struct {
	ResultType string       `json:"resultType,omitempty"`
	Skills     []skillEntry `json:"skills"`
	TTLMillis  int          `json:"ttlMs,omitempty"`
	CacheScope string       `json:"cacheScope,omitempty"`
}

type skillsGetResult struct {
	ResultType string     `json:"resultType,omitempty"`
	Skill      skillEntry `json:"skill"`
	TTLMillis  int        `json:"ttlMs,omitempty"`
	CacheScope string     `json:"cacheScope,omitempty"`
}

type resourceDefinition struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
	Size        int    `json:"size,omitempty"`
}

type resourcesListResult struct {
	ResultType string               `json:"resultType,omitempty"`
	Resources  []resourceDefinition `json:"resources"`
	TTLMillis  int                  `json:"ttlMs,omitempty"`
	CacheScope string               `json:"cacheScope,omitempty"`
}

type resourceContents struct {
	URI      string         `json:"uri"`
	MimeType string         `json:"mimeType,omitempty"`
	Text     *string        `json:"text,omitempty"`
	Blob     []byte         `json:"blob,omitempty"`
	Meta     map[string]any `json:"_meta,omitempty"`
}

type resourcesReadResult struct {
	ResultType string             `json:"resultType,omitempty"`
	Contents   []resourceContents `json:"contents"`
	TTLMillis  int                `json:"ttlMs,omitempty"`
	CacheScope string             `json:"cacheScope,omitempty"`
}

// cacheFields returns resultType, ttlMs and cacheScope for a stateless
// request, or nothing. Skills are fixed for a Server's lifetime and the same
// for every caller.
func cacheFields(modern bool) (string, int, string) {
	if !modern {
		return "", 0, ""
	}

	return resultComplete, listTTLMillis, cacheScopePublic
}

// handleSkills answers the skills and resources methods: skill files and
// MCP Apps pages (WithUIResources) are the server's resources. It reports
// false when the method is not one of them or the server has neither, so the
// caller answers "method not found".
func (s *Server) handleSkills(w http.ResponseWriter, req *jsonRPCRequest, modern bool) bool {
	if s.skills == nil && len(s.uiResources) == 0 {
		return false
	}

	rt, ttl, scope := cacheFields(modern)

	switch req.Method {
	case methodSkillsList, methodSkillsGet:
		if s.skills == nil {
			return false
		}

		s.handleSkillMethod(w, req, rt, ttl, scope)
	case methodResourcesList:
		var defs []resourceDefinition

		if s.skills != nil {
			for _, u := range s.skills.order {
				f := s.skills.files[u]
				defs = append(defs, resourceDefinition{URI: u, Name: f.name, Description: f.description, MimeType: f.mimeType, Size: len(f.data)})
			}
		}

		defs = append(defs, s.uiResourceDefinitions()...)

		writeResult(w, req.ID, resourcesListResult{ResultType: rt, Resources: defs, TTLMillis: ttl, CacheScope: scope})
	case methodResourcesRead:
		uri := paramURI(req)

		c, ok := s.uiResourceContents(uri)
		if !ok {
			c, ok = s.skillContents(uri)
		}

		if !ok {
			writeError(w, req.ID, codeInvalidParams, fmt.Sprintf("Unknown resource: %q", uri))

			return true
		}

		writeResult(w, req.ID, resourcesReadResult{ResultType: rt, Contents: []resourceContents{c}, TTLMillis: ttl, CacheScope: scope})
	default:
		return false
	}

	return true
}

// skillContents is the resources/read contents of a skill file, or false.
func (s *Server) skillContents(uri string) (resourceContents, bool) {
	if s.skills == nil {
		return resourceContents{}, false
	}

	f, ok := s.skills.files[uri]
	if !ok {
		return resourceContents{}, false
	}

	c := resourceContents{URI: uri, MimeType: f.mimeType}
	if f.isText() {
		text := string(f.data)
		c.Text = &text
	} else {
		c.Blob = bytes.Clone(f.data)
	}

	return c, true
}

// handleSkillMethod answers skills/list and skills/get.
func (s *Server) handleSkillMethod(w http.ResponseWriter, req *jsonRPCRequest, rt string, ttl int, scope string) {
	if req.Method == methodSkillsList {
		writeResult(w, req.ID, skillsListResult{ResultType: rt, Skills: s.skills.entries, TTLMillis: ttl, CacheScope: scope})

		return
	}

	i, ok := s.skills.byURI[paramURI(req)]
	if !ok {
		writeError(w, req.ID, codeInvalidParams, fmt.Sprintf("Unknown skill: %q", paramURI(req)))

		return
	}

	writeResult(w, req.ID, skillsGetResult{ResultType: rt, Skill: s.skills.entries[i], TTLMillis: ttl, CacheScope: scope})
}

func paramURI(req *jsonRPCRequest) string {
	var p struct {
		URI string `json:"uri"`
	}

	_ = json.Unmarshal(req.Params, &p)

	return p.URI
}
