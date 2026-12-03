package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

// Prompts are templates the user picks, usually from a slash-command or "+"
// menu in the client, which then fill the conversation with the messages the
// server builds. Unlike skills the model does not choose them; they suit
// recurring tasks a user starts by name ("similar articles", "today's
// summary").

const (
	methodPromptsList = "prompts/list"
	methodPromptsGet  = "prompts/get"

	codeInternalError = -32603
)

// Roles of a prompt message.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
)

// Prompt is one prompt a Server offers.
type Prompt struct {
	// Name identifies the prompt, e.g. "similar_articles".
	Name string
	// Title is an optional human-readable name for menus.
	Title string
	// Description tells the user what the prompt does.
	Description string
	// Arguments are what the client asks the user for before getting the
	// prompt.
	Arguments []PromptArgument
	// Messages builds the prompt's messages from the arguments. Required
	// arguments have been checked to be present and non-empty. ctx carries
	// the caller's Authorization like a tool handler's does.
	Messages func(ctx context.Context, args map[string]string) ([]PromptMessage, error)
}

// PromptArgument is one argument of a Prompt.
type PromptArgument struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

// PromptMessage is one message of a prompts/get result.
type PromptMessage struct {
	Role    string  `json:"role"`
	Content Content `json:"content"`
}

// UserMessage returns a user message of text.
func UserMessage(text string) PromptMessage {
	return PromptMessage{Role: RoleUser, Content: TextContent(text)}
}

// AssistantMessage returns an assistant message of text.
func AssistantMessage(text string) PromptMessage {
	return PromptMessage{Role: RoleAssistant, Content: TextContent(text)}
}

// WithPrompts makes the server offer prompts: it declares the prompts
// capability and answers prompts/list and prompts/get. It returns s for
// chaining, must be called before the server starts handling requests, and
// panics on a prompt without a name or Messages, or on a repeated name.
func (s *Server) WithPrompts(prompts ...Prompt) *Server {
	if len(prompts) == 0 {
		return s
	}

	s.prompts = append([]Prompt(nil), prompts...)
	s.promptMap = make(map[string]*Prompt, len(prompts))

	for i := range s.prompts {
		p := &s.prompts[i]
		if p.Name == "" || p.Messages == nil {
			panic(fmt.Sprintf("mcp: prompt %d needs a Name and Messages", i))
		}

		if _, dup := s.promptMap[p.Name]; dup {
			panic("mcp: prompt " + p.Name + " given twice")
		}

		s.promptMap[p.Name] = p
	}

	return s
}

type promptDefinition struct {
	Name        string           `json:"name"`
	Title       string           `json:"title,omitempty"`
	Description string           `json:"description,omitempty"`
	Arguments   []PromptArgument `json:"arguments,omitempty"`
}

type promptsListResult struct {
	ResultType string             `json:"resultType,omitempty"`
	Prompts    []promptDefinition `json:"prompts"`
	TTLMillis  int                `json:"ttlMs,omitempty"`
	CacheScope string             `json:"cacheScope,omitempty"`
}

type promptsGetResult struct {
	ResultType  string          `json:"resultType,omitempty"`
	Description string          `json:"description,omitempty"`
	Messages    []PromptMessage `json:"messages"`
}

// handlePrompts answers prompts/list and prompts/get. It reports false when
// the method is neither or the server has no prompts.
func (s *Server) handlePrompts(ctx context.Context, w http.ResponseWriter, req *jsonRPCRequest, modern bool) bool {
	if len(s.prompts) == 0 {
		return false
	}

	rt, ttl, scope := cacheFields(modern)

	switch req.Method {
	case methodPromptsList:
		defs := make([]promptDefinition, 0, len(s.prompts))
		for _, p := range s.prompts {
			defs = append(defs, promptDefinition{Name: p.Name, Title: p.Title, Description: p.Description, Arguments: p.Arguments})
		}

		writeResult(w, req.ID, promptsListResult{ResultType: rt, Prompts: defs, TTLMillis: ttl, CacheScope: scope})
	case methodPromptsGet:
		s.getPrompt(ctx, w, req, rt)
	default:
		return false
	}

	return true
}

func (s *Server) getPrompt(ctx context.Context, w http.ResponseWriter, req *jsonRPCRequest, resultType string) {
	var params struct {
		Name      string            `json:"name"`
		Arguments map[string]string `json:"arguments"`
	}

	if err := json.Unmarshal(req.Params, &params); err != nil {
		writeError(w, req.ID, codeInvalidParams, "Invalid params: "+err.Error())

		return
	}

	p, ok := s.promptMap[params.Name]
	if !ok {
		writeError(w, req.ID, codeInvalidParams, fmt.Sprintf("Unknown prompt: %q", params.Name))

		return
	}

	if params.Arguments == nil {
		params.Arguments = map[string]string{}
	}

	for _, a := range p.Arguments {
		if a.Required && params.Arguments[a.Name] == "" {
			writeError(w, req.ID, codeInvalidParams, fmt.Sprintf("Missing required argument %q", a.Name))

			return
		}
	}

	messages, err := p.Messages(ctx, params.Arguments)
	if err == nil {
		err = checkMessages(messages)
	}

	if err != nil {
		writeError(w, req.ID, codeInternalError, fmt.Sprintf("Prompt %q failed: %v", p.Name, err))

		return
	}

	writeResult(w, req.ID, promptsGetResult{ResultType: resultType, Description: p.Description, Messages: messages})
}

func checkMessages(messages []PromptMessage) error {
	for _, m := range messages {
		if m.Role != RoleUser && m.Role != RoleAssistant {
			return fmt.Errorf("message role %q is neither user nor assistant", m.Role)
		}

		if m.Content.typ == "" {
			return errors.New("message without content; use UserMessage, AssistantMessage or TextContent")
		}
	}

	return nil
}
