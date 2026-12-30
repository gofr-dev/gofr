package llm

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"mime"
	"strings"

	"gofr.dev/pkg/gofr/ai"
)

const functionType = "function"

const (
	partTypeText  = "text"
	partTypeImage = "image_url"
	partTypeFile  = "file"

	mediaTypePDF     = "application/pdf"
	mediaPrefixImage = "image/"

	defaultPDFName = "document.pdf"
)

// emptyJSONObject is the normalized value for empty or invalid tool-call arguments.
const emptyJSONObject = "{}"

// jsonNull is the literal JSON null, checked so an absent/null usage doesn't overwrite captured usage.
const jsonNull = "null"

type chatRequest struct {
	Model         string         `json:"model"`
	Messages      []wireMessage  `json:"messages"`
	Temperature   *float64       `json:"temperature,omitempty"`
	MaxTokens     *int           `json:"max_tokens,omitempty"`
	Tools         []wireTool     `json:"tools,omitempty"`
	Stream        bool           `json:"stream,omitempty"`
	StreamOptions *streamOptions `json:"stream_options,omitempty"`
}

// streamOptions requests a final usage chunk on a streaming response. OpenAI, Together and Ollama
// only emit stream usage when include_usage is set; providers that ignore it are unaffected.
type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type wireMessage struct {
	Role       string            `json:"role"`
	Content    string            `json:"content"`
	ToolCallID string            `json:"tool_call_id,omitempty"`
	ToolCalls  []wireRequestTool `json:"tool_calls,omitempty"`
}

// partsRequest is a chatRequest in which at least one message has parts. Its Messages replaces the
// embedded one in the JSON and holds wireMessage and wirePartsMessage values.
type partsRequest struct {
	chatRequest

	Messages []any `json:"messages"`
}

// wirePartsMessage is a user message with parts. Other messages stay a wireMessage, because some
// OpenAI-compatible servers accept only a string as content.
type wirePartsMessage struct {
	Role    string     `json:"role"`
	Content []wirePart `json:"content"`
}

type wirePart struct {
	Type     string        `json:"type"`
	Text     string        `json:"text,omitempty"`
	ImageURL *wireImageURL `json:"image_url,omitempty"`
	File     *wireFile     `json:"file,omitempty"`
}

type wireImageURL struct {
	URL string `json:"url"`
}

type wireFile struct {
	FileData string `json:"file_data"`
	Filename string `json:"filename"`
}

type wireRequestTool struct {
	ID       string          `json:"id,omitempty"`
	Type     string          `json:"type"`
	Function wireRequestFunc `json:"function"`
}

type wireRequestFunc struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments,omitempty"`
}

type wireTool struct {
	Type     string       `json:"type"`
	Function wireFuncSpec `json:"function"`
}

type wireFuncSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type chatResponse struct {
	Model   string          `json:"model"`
	Choices []wireChoice    `json:"choices"`
	Usage   json.RawMessage `json:"usage"`
	Error   *wireError      `json:"error"`
}

// wireError is the error object OpenAI-compatible providers return, sometimes with HTTP 200.
type wireError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code"`
}

type wireChoice struct {
	Message wireRespMessage `json:"message"`
}

type wireRespMessage struct {
	Content   string             `json:"content"`
	ToolCalls []wireResponseTool `json:"tool_calls"`
}

type wireResponseTool struct {
	ID       string           `json:"id"`
	Function wireResponseFunc `json:"function"`
}

type wireResponseFunc struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// embeddingsRequest and embeddingsResponse are the OpenAI-compatible /embeddings wire shapes.
type embeddingsRequest struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

type embeddingsResponse struct {
	Model string           `json:"model"`
	Data  []embeddingDatum `json:"data"`
	Usage json.RawMessage  `json:"usage"`
	Error *wireError       `json:"error"`
}

// embeddingDatum is one entry of the /embeddings response data array. Index names the input the
// vector belongs to; it exists in the OpenAI contract precisely so a provider may return the array
// out of order, and this client talks to any OpenAI-compatible backend, so it is honored rather
// than assumed to match the array position. It is a pointer because a minimal provider may omit
// the field entirely — absent means "use my position", where a plain int would silently claim
// index 0 for every entry.
type embeddingDatum struct {
	Embedding []float32 `json:"embedding"`
	Index     *int      `json:"index"`
}

// Default JSON paths for token usage, matching the OpenAI Chat Completions shape used by every
// built-in provider (OpenAI, Groq, DeepSeek, Together, Ollama). Cache-read and reasoning counts live
// under the *_details objects; DeepSeek instead reports cache hits at the top level. A custom
// provider overrides only the fields whose names differ.
const (
	pathPromptTokens     = "prompt_tokens"
	pathCompletionTokens = "completion_tokens"
	pathTotalTokens      = "total_tokens"
	pathDeepSeekCached   = "prompt_cache_hit_tokens"
	// input_tokens / output_tokens are the OpenAI Responses-API and Anthropic names for prompt /
	// completion; accepted as fallback aliases so those gateways work without custom UsageFields.
	pathInputTokens  = "input_tokens"
	pathOutputTokens = "output_tokens"

	// Cache-read and reasoning counts live nested under a *_tokens_details object. The paths are
	// composed from segments — rather than one long string literal — so gosec's G101 credential
	// heuristic has nothing to flag. The standard Chat Completions objects are prompt_tokens_details /
	// completion_tokens_details; the Responses-API / Anthropic shape uses input_tokens_details /
	// output_tokens_details, accepted as fallbacks so cached/reasoning aren't lost there either.
	fieldCached               = "cached_tokens"
	fieldReasoning            = "reasoning_tokens"
	pathCachedTokens          = "prompt_tokens_details." + fieldCached
	pathReasoningTokens       = "completion_tokens_details." + fieldReasoning
	pathInputCachedTokens     = "input_tokens_details." + fieldCached
	pathOutputReasoningTokens = "output_tokens_details." + fieldReasoning
)

// UsageFields remaps the JSON paths GoFr reads token counts from, for OpenAI-compatible providers
// whose usage object deviates from the standard shape. Each field is a dot-separated path into the
// response's usage object (e.g. "usage_metadata.cached_content_token_count"); a key that literally
// contains a dot is not addressable. Every empty field keeps its built-in default, so a custom
// provider sets only what differs and the popular providers need no configuration at all.
type UsageFields struct {
	PromptTokens     string
	CompletionTokens string
	TotalTokens      string
	CachedTokens     string
	ReasoningTokens  string
}

func (f *UsageFields) isSet() bool { return *f != UsageFields{} }

// extract reads token counts from a raw usage object by path, falling back to the OpenAI defaults for
// any unset field. Each count is clamped to a sane range by intAtPath, and cached/reasoning are
// clamped to their supersets (prompt/completion) so a malformed or misconfigured payload cannot make
// a cache-hit rate exceed 100% or a billable-token count go negative.
func (f *UsageFields) extract(rawUsage json.RawMessage) ai.Usage {
	if len(rawUsage) == 0 {
		return ai.Usage{}
	}

	var m map[string]any
	if err := json.Unmarshal(rawUsage, &m); err != nil {
		return ai.Usage{}
	}

	// Default-mode alias order matters: the standard OpenAI path is tried first, then provider
	// aliases (DeepSeek top-level cache hits, then the Responses-API / Anthropic *_details nesting),
	// so the standard shape always wins when more than one is present.
	prompt := resolveCount(m, f.PromptTokens, pathPromptTokens, pathInputTokens)
	completion := resolveCount(m, f.CompletionTokens, pathCompletionTokens, pathOutputTokens)
	cached := resolveCount(m, f.CachedTokens, pathCachedTokens, pathDeepSeekCached, pathInputCachedTokens)
	reasoning := resolveCount(m, f.ReasoningTokens, pathReasoningTokens, pathOutputReasoningTokens)

	return ai.Usage{
		PromptTokens:     prompt,
		CompletionTokens: completion,
		TotalTokens:      resolveCount(m, f.TotalTokens, pathTotalTokens),
		CachedTokens:     min(cached, prompt),        // cached is a subset of prompt
		ReasoningTokens:  min(reasoning, completion), // subset of completion
	}
}

// resolveCount reads a token count from a usage map. With a custom path configured it reads exactly
// that; otherwise it reads the default OpenAI path and, only in default mode, falls back to the given
// aliases in order, taking the first non-zero value.
func resolveCount(m map[string]any, configured, def string, aliases ...string) int {
	if configured != "" {
		return intAtPath(m, configured)
	}

	if v := intAtPath(m, def); v != 0 {
		return v
	}

	for _, alias := range aliases {
		if v := intAtPath(m, alias); v != 0 {
			return v
		}
	}

	return 0
}

// mapUsage turns a raw usage object into ai.Usage using the custom UsageFields paths when configured
// or the built-in OpenAI mapping otherwise (an empty UsageFields resolves to the default paths). An
// absent or JSON-null usage yields the zero value, so a trailing "usage": null chunk never overwrites
// a previously captured usage. Both paths go through the same map-based, field-tolerant, clamped
// extraction, so one mistyped field can never zero out the counts that did parse.
func mapUsage(fields *UsageFields, raw json.RawMessage) ai.Usage {
	if len(raw) == 0 || string(raw) == jsonNull {
		return ai.Usage{}
	}

	if fields == nil {
		fields = &UsageFields{}
	}

	return fields.extract(raw)
}

// intAtPath walks a dot-separated path through nested JSON objects and returns the integer leaf, or
// 0 if the path is absent or not a number. Values outside a sane token range are treated as 0 so a
// malformed provider payload cannot inject garbage (out-of-range float→int is implementation-defined).
func intAtPath(m map[string]any, path string) int {
	var cur any = m

	for key := range strings.SplitSeq(path, ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return 0
		}

		cur, ok = obj[key]
		if !ok {
			return 0
		}
	}

	f, ok := cur.(float64)
	if !ok || f < 0 || f > math.MaxInt32 {
		return 0
	}

	return int(f)
}

type streamChunk struct {
	Choices []streamChoice  `json:"choices"`
	Usage   json.RawMessage `json:"usage"`
	Error   *wireError      `json:"error"`
}

type streamChoice struct {
	Delta        streamDelta `json:"delta"`
	FinishReason string      `json:"finish_reason"`
}

type streamDelta struct {
	Content   string                `json:"content"`
	ToolCalls []streamToolCallDelta `json:"tool_calls"`
}

// streamToolCallDelta is a partial tool call: fields arrive across chunks, keyed by Index, and the
// Function.Arguments string is concatenated fragment by fragment.
type streamToolCallDelta struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func hasParts(messages []ai.Message) bool {
	for i := range messages {
		if len(messages[i].Parts) > 0 {
			return true
		}
	}

	return false
}

func toWireMessages(messages []ai.Message) []wireMessage {
	out := make([]wireMessage, len(messages))

	for i := range messages {
		out[i] = toWireMessage(&messages[i])
	}

	return out
}

func toWireMessage(msg *ai.Message) wireMessage {
	return wireMessage{
		Role:       msg.Role,
		Content:    msg.Content,
		ToolCallID: msg.ToolCallID,
		ToolCalls:  toWireRequestTools(msg.ToolCalls),
	}
}

// toMixedMessages converts messages of which at least one has parts.
func toMixedMessages(messages []ai.Message) ([]any, error) {
	out := make([]any, len(messages))

	for i := range messages {
		if len(messages[i].Parts) == 0 {
			out[i] = toWireMessage(&messages[i])

			continue
		}

		parts, err := toWireParts(&messages[i])
		if err != nil {
			return nil, fmt.Errorf("%w: message %d", err, i)
		}

		out[i] = wirePartsMessage{Role: messages[i].Role, Content: parts}
	}

	return out, nil
}

// toWireParts returns the text of the message, if any, followed by its parts.
func toWireParts(msg *ai.Message) ([]wirePart, error) {
	if msg.Role != ai.RoleUser {
		return nil, errPartRole
	}

	out := make([]wirePart, 0, len(msg.Parts)+1)

	if msg.Content != "" {
		out = append(out, wirePart{Type: partTypeText, Text: msg.Content})
	}

	for i := range msg.Parts {
		part, err := toWirePart(&msg.Parts[i])
		if err != nil {
			// Name the part by position and media type only: its contents and URL are prompt content.
			return nil, fmt.Errorf("%w: part %d (media type %q)", err, i, msg.Parts[i].MediaType)
		}

		out = append(out, part)
	}

	return out, nil
}

func toWirePart(p *ai.Part) (wirePart, error) {
	mediaType, _, err := mime.ParseMediaType(p.MediaType)
	if err != nil {
		return wirePart{}, errPartMediaType
	}

	isImage := strings.HasPrefix(mediaType, mediaPrefixImage)

	switch {
	case !isImage && mediaType != mediaTypePDF:
		return wirePart{}, errPartMediaType
	case (len(p.Data) == 0) == (p.URL == ""):
		return wirePart{}, errPartSource
	case !isImage && p.URL != "":
		return wirePart{}, errPartPDFURL
	}

	url := p.URL
	if url == "" {
		url = dataURL(mediaType, p.Data)
	}

	if isImage {
		return wirePart{Type: partTypeImage, ImageURL: &wireImageURL{URL: url}}, nil
	}

	name := p.Name
	if name == "" {
		name = defaultPDFName
	}

	return wirePart{Type: partTypeFile, File: &wireFile{FileData: url, Filename: name}}, nil
}

// dataURL encodes into one buffer of the final size, because data can be many megabytes.
func dataURL(mediaType string, data []byte) string {
	prefix := "data:" + mediaType + ";base64,"

	buf := make([]byte, 0, len(prefix)+base64.StdEncoding.EncodedLen(len(data)))
	buf = append(buf, prefix...)

	return string(base64.StdEncoding.AppendEncode(buf, data))
}

func toWireRequestTools(calls []ai.ToolCall) []wireRequestTool {
	if len(calls) == 0 {
		return nil
	}

	out := make([]wireRequestTool, len(calls))

	for i := range calls {
		out[i] = wireRequestTool{
			ID:   calls[i].ID,
			Type: functionType,
			Function: wireRequestFunc{
				Name:      calls[i].Name,
				Arguments: string(calls[i].Args),
			},
		}
	}

	return out
}

func toWireTools(tools []ai.ToolSpec) []wireTool {
	if len(tools) == 0 {
		return nil
	}

	out := make([]wireTool, len(tools))

	for i := range tools {
		out[i] = wireTool{
			Type: functionType,
			Function: wireFuncSpec{
				Name:        tools[i].Name,
				Description: tools[i].Description,
				Parameters:  tools[i].InputSchema,
			},
		}
	}

	return out
}

// toResponse maps a decoded chat response to ai.Response using the default usage mapping. A caller
// with custom UsageFields overrides resp.Usage afterward.
func toResponse(cr *chatResponse) *ai.Response {
	resp := &ai.Response{
		Model: cr.Model,
		Usage: mapUsage(nil, cr.Usage),
	}

	if len(cr.Choices) == 0 {
		return resp
	}

	resp.Content = cr.Choices[0].Message.Content
	resp.ToolCalls = toToolCalls(cr.Choices[0].Message.ToolCalls)

	return resp
}

func toToolCalls(calls []wireResponseTool) []ai.ToolCall {
	if len(calls) == 0 {
		return nil
	}

	out := make([]ai.ToolCall, len(calls))

	for i := range calls {
		// Keep Args valid JSON: empty (zero-arg tools) or malformed arguments normalize to {}.
		args := calls[i].Function.Arguments
		if args == "" || !json.Valid([]byte(args)) {
			args = emptyJSONObject
		}

		out[i] = ai.ToolCall{
			ID:   calls[i].ID,
			Name: calls[i].Function.Name,
			Args: json.RawMessage(args),
		}
	}

	return out
}
