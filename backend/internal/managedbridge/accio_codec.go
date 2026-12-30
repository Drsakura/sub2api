package managedbridge

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

var (
	errAccioInput  = errors.New("accio: invalid or unsupported chat request")
	errAccioOutput = errors.New("accio: invalid or incomplete model response")
)

type accioObject = map[string]any

func accioID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

type accioFunction struct {
	Name        string          `json:"name"`
	Arguments   string          `json:"arguments"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type accioTool struct {
	ID       string        `json:"id"`
	Type     string        `json:"type"`
	Function accioFunction `json:"function"`
}

// Text is returned separately for the system instruction and tool results.
// Only inline images are accepted; the bridge never fetches client URLs.
func accioParts(content any) ([]accioObject, string, error) {
	var parts []accioObject
	var text strings.Builder
	switch v := content.(type) {
	case nil:
	case string:
		if v != "" {
			parts = append(parts, accioObject{"text": v})
		}
		return parts, v, nil
	case []any:
		for _, item := range v {
			block, _ := item.(accioObject)
			switch block["type"] {
			case "text":
				s, ok := block["text"].(string)
				if !ok {
					return nil, "", errAccioInput
				}
				if s != "" {
					_, _ = text.WriteString(s)
					parts = append(parts, accioObject{"text": s})
				}
			case "image_url":
				img, _ := block["image_url"].(accioObject)
				url, _ := img["url"].(string)
				prefix, data, ok := strings.Cut(url, ";base64,")
				if !ok || !strings.HasPrefix(prefix, "data:image/") || data == "" {
					return nil, "", errAccioInput
				}
				if _, err := base64.StdEncoding.DecodeString(data); err != nil {
					return nil, "", errAccioInput
				}
				parts = append(parts, accioObject{"inline_data": accioObject{"mime_type": prefix[5:], "data": data}})
			default:
				return nil, "", errAccioInput
			}
		}
	default:
		return nil, "", errAccioInput
	}
	return parts, text.String(), nil
}

// Construct an allowlisted request. Team and model come exclusively from the
// server's binding and catalog. JSON schema/argument keys are user data and
// must not be case-converted with the surrounding wire protocol.
func accioRequest(input []byte, modelCode, team string) (map[string]any, error) {
	var in struct {
		Messages []struct {
			Role       string      `json:"role"`
			Content    any         `json:"content"`
			ToolCalls  []accioTool `json:"tool_calls"`
			ToolCallID string      `json:"tool_call_id"`
		} `json:"messages"`
		Tools         []accioTool `json:"tools"`
		ToolChoice    string      `json:"tool_choice"`
		N             *int        `json:"n"`
		MaxTokens     *int        `json:"max_tokens"`
		MaxCompletion *int        `json:"max_completion_tokens"`
		Temperature   *float64    `json:"temperature"`
		Stop          any         `json:"stop"`
	}
	team = strings.TrimSpace(team)
	if team == "" || strings.TrimSpace(modelCode) == "" || json.Unmarshal(input, &in) != nil || (in.N != nil && *in.N != 1) {
		return nil, errAccioInput
	}
	limit := 8192
	if in.MaxCompletion != nil {
		limit = *in.MaxCompletion
	} else if in.MaxTokens != nil {
		limit = *in.MaxTokens
	}
	if limit < 1 {
		return nil, errAccioInput
	}
	stop := []string{}
	switch v := in.Stop.(type) {
	case nil:
	case string:
		stop = append(stop, v)
	case []any:
		for _, s := range v {
			value, ok := s.(string)
			if !ok {
				return nil, errAccioInput
			}
			stop = append(stop, value)
		}
	default:
		return nil, errAccioInput
	}
	id := accioID()
	out := accioObject{
		"model": modelCode, "team_id": team, "incremental": true,
		"request_id": id, "user_request_id": id, "message_id": accioID(),
		"max_output_tokens": limit, "stop_sequences": stop,
		"properties": accioObject{"normalized_response": "true"},
	}
	if in.Temperature != nil {
		out["temperature"] = *in.Temperature
	}
	switch in.ToolChoice {
	case "none":
		in.Tools = nil
	case "", "auto":
	default:
		return nil, errAccioInput
	}
	var tools []accioObject
	for _, tool := range in.Tools {
		f := tool.Function
		if f.Name == "" || (tool.Type != "function" && tool.Type != "") {
			return nil, errAccioInput
		}
		schema := string(f.Parameters)
		if schema == "" || schema == "null" {
			schema = `{"type":"object","properties":{}}`
		}
		tools = append(tools, accioObject{"name": f.Name, "description": f.Description, "parameters_json": schema})
	}
	if len(tools) > 0 {
		out["tools"] = tools
	}
	var contents, images []accioObject
	var system []string
	appendParts := func(role string, parts []accioObject) {
		if len(parts) > 0 {
			contents = append(contents, accioObject{"role": role, "parts": parts})
		}
	}
	names := map[string]string{}
	for _, m := range in.Messages {
		parts, text, err := accioParts(m.Content)
		if err != nil {
			return nil, err
		}
		// Keep parallel function results adjacent. Images follow the entire batch.
		if m.Role != "tool" {
			appendParts("user", images)
			images = nil
		}
		switch m.Role {
		case "system", "developer":
			for _, p := range parts {
				if p["inline_data"] != nil {
					return nil, errAccioInput
				}
			}
			if text != "" {
				system = append(system, text)
			}
		case "user":
			appendParts("user", parts)
		case "assistant":
			for _, call := range m.ToolCalls {
				f := call.Function
				if call.ID == "" || f.Name == "" {
					return nil, errAccioInput
				}
				names[call.ID] = f.Name
				if f.Arguments == "" {
					f.Arguments = "{}"
				}
				parts = append(parts, accioObject{"function_call": accioObject{
					"id": call.ID, "name": f.Name, "args_json": f.Arguments,
				}})
			}
			appendParts("model", parts)
		case "tool":
			name := names[m.ToolCallID]
			if name == "" {
				return nil, errAccioInput
			}
			delete(names, m.ToolCallID)
			for _, p := range parts {
				if p["inline_data"] != nil {
					images = append(images, p)
				}
			}
			appendParts("user", []accioObject{{"function_response": accioObject{
				"id": m.ToolCallID, "name": name, "response_json": text,
			}}})
		default:
			return nil, errAccioInput
		}
	}
	appendParts("user", images)
	if len(contents) == 0 {
		return nil, errAccioInput
	}
	if len(system) > 0 {
		out["system_instruction"] = strings.Join(system, "\n\n")
	}
	out["contents"] = contents
	return out, nil
}

func accioField(obj accioObject, keys ...string) any {
	for _, key := range keys {
		if v := obj[key]; v != nil {
			return v
		}
	}
	return nil
}

type accioUsage map[string]int64

func (u accioUsage) record(frame accioObject) {
	meta, _ := accioField(frame, "usage_metadata", "usageMetadata").(accioObject)
	add := func(key string, value any) {
		if v, ok := value.(float64); ok && v >= 0 && v < 1<<53 {
			u[key] = max(u[key], int64(v))
		}
	}
	add("prompt_tokens", accioField(meta, "prompt_token_count", "promptTokenCount"))
	add("completion_tokens", accioField(meta, "candidates_token_count", "candidatesTokenCount"))
	add("total_tokens", accioField(meta, "total_token_count", "totalTokenCount"))
	add("reasoning_tokens", accioField(meta, "thoughts_token_count", "thoughtsTokenCount"))
	add("cached_tokens", accioField(meta, "cached_content_token_count", "cachedContentTokenCount"))
	add("cache_write_tokens", accioField(meta, "cache_write_input_tokens", "cacheWriteInputTokens"))
	var decoded accioObject
	if raw, ok := accioField(frame, "raw_response_json", "rawResponseJson").(string); ok && json.Unmarshal([]byte(raw), &decoded) == nil {
		b, _ := accioField(decoded, "amazon-bedrock-invocationMetrics", "amazonBedrockInvocationMetrics").(accioObject)
		add("cached_tokens", b["cacheReadInputTokenCount"])
		add("cache_write_tokens", b["cacheWriteInputTokenCount"])
	}
}

func (u accioUsage) result() accioObject {
	// Some upstreams count reasoning separately. Only include it when
	// the reported total confirms it was omitted from candidate tokens.
	completion := u["completion_tokens"]
	total, ok := u["total_tokens"]
	if reasoning := u["reasoning_tokens"]; ok && reasoning > 0 && total == u["prompt_tokens"]+completion+reasoning {
		completion += reasoning
	}
	if !ok {
		total = u["prompt_tokens"] + u["completion_tokens"]
	}
	out := accioObject{"prompt_tokens": u["prompt_tokens"], "completion_tokens": completion, "total_tokens": total}
	details := accioObject{}
	for _, k := range []string{"cached_tokens", "cache_write_tokens"} {
		if v, ok := u[k]; ok {
			details[k] = v
		}
	}
	if len(details) > 0 {
		out["prompt_tokens_details"] = details
	}
	if v, ok := u["reasoning_tokens"]; ok {
		out["completion_tokens_details"] = accioObject{"reasoning_tokens": v}
	}
	return out
}

type accioCall struct {
	id, name string
	args     strings.Builder
}

// One pull-based decoder for both modes. No background pump can outlive the
// downstream reader; Close and cancellation both interrupt a blocked Read.
type accioDecoder struct {
	ctx               context.Context
	scan              *bufio.Scanner
	remaining         *io.LimitedReader
	closeBody         func()
	stop              func() bool
	stream, started   bool
	model, id, finish string
	created           int64
	usage             accioUsage
	calls             []*accioCall
	byID              map[string]*accioCall
	text, thought     strings.Builder
	buf               bytes.Buffer
	err               error
}

func (d *accioDecoder) Close() error { d.stop(); d.closeBody(); return nil }

func (d *accioDecoder) event(delta accioObject, finish any) {
	chunk := accioObject{"object": "chat.completion.chunk", "id": d.id, "created": d.created, "model": d.model}
	if delta == nil {
		chunk["choices"] = []any{}
		chunk["usage"] = d.usage.result()
	} else {
		if !d.started {
			delta["role"] = "assistant"
			d.started = true
		}
		chunk["choices"] = []accioObject{{"index": 0, "delta": delta, "finish_reason": finish}}
	}
	_, _ = d.buf.WriteString("data: ")
	_ = json.NewEncoder(&d.buf).Encode(chunk)
	_ = d.buf.WriteByte('\n')
}

func (d *accioDecoder) call(v any) error {
	if v == nil {
		return nil
	}
	c, _ := v.(accioObject)
	id, _ := c["id"].(string)
	name, _ := c["name"].(string)
	if id == "" {
		id = fmt.Sprintf("call_%d", len(d.calls))
	}
	call := d.byID[id]
	if call == nil {
		if name == "" || len(d.calls) >= 256 {
			return errAccioOutput
		}
		call = &accioCall{id: id, name: name}
		d.byID[id] = call
		d.calls = append(d.calls, call)
	} else if name != "" && name != call.name {
		return errAccioOutput
	}
	if raw := accioField(c, "args_json", "argsJson"); raw != nil {
		s, ok := raw.(string)
		if !ok {
			return errAccioOutput
		}
		// Providers can emit cumulative snapshots or just the new suffix.
		if rest, ok := strings.CutPrefix(s, call.args.String()); ok {
			s = rest
		}
		_, _ = call.args.WriteString(s)
	}
	return nil
}

func (d *accioDecoder) frame(raw []byte) error {
	var f accioObject
	if json.Unmarshal(raw, &f) != nil || f == nil {
		return errAccioOutput
	}
	code := accioField(f, "error_code", "errorCode")
	msg := accioField(f, "error_message", "errorMessage")
	hasError := (code != nil && code != "") || (msg != nil && msg != "")
	if f["error"] != nil || (hasError && code != "200" && code != float64(200)) {
		return errAccioOutput
	}
	d.usage.record(f)
	if reason, _ := accioField(f, "finish_reason", "finishReason").(string); reason != "" {
		d.finish = "stop"
		if strings.EqualFold(reason, "MAX_TOKENS") {
			d.finish = "length"
		}
	} else if d.finish == "" && accioField(f, "turn_complete", "turnComplete") == true {
		d.finish = "stop"
	}
	content, _ := f["content"].(accioObject)
	parts, _ := content["parts"].([]any)
	for _, part := range parts {
		p, _ := part.(accioObject)
		if s, _ := p["text"].(string); s != "" {
			key, b := "content", &d.text
			if p["thought"] == true {
				key, b = "reasoning_content", &d.thought
			}
			if d.stream {
				d.event(accioObject{key: s}, nil)
			} else {
				_, _ = b.WriteString(s)
			}
		}
		if err := d.call(accioField(p, "function_call", "functionCall")); err != nil {
			return err
		}
	}
	return d.call(accioField(f, "function_call", "functionCall"))
}

func (d *accioDecoder) finalize() error {
	if d.finish == "" || (!d.started && d.text.Len()+d.thought.Len()+len(d.calls) == 0 && d.finish != "length") {
		return errAccioOutput
	}
	var tools []accioObject
	for i, c := range d.calls {
		args := c.args.String()
		if args == "" {
			args = "{}"
		}
		if !json.Valid([]byte(args)) || !strings.HasPrefix(strings.TrimSpace(args), "{") {
			return errAccioOutput
		}
		tool := accioObject{"type": "function", "id": c.id, "function": accioObject{"name": c.name, "arguments": args}}
		if d.stream {
			tool["index"] = i
		}
		tools = append(tools, tool)
	}
	if len(tools) > 0 {
		d.finish = "tool_calls"
	}
	if d.stream {
		for _, tool := range tools {
			d.event(accioObject{"tool_calls": []accioObject{tool}}, nil)
		}
		if !d.started {
			d.event(accioObject{"content": ""}, nil)
		}
		d.event(accioObject{}, d.finish)
		if len(d.usage) > 0 {
			d.event(nil, nil)
		}
		_, _ = d.buf.WriteString("data: [DONE]\n\n")
		return nil
	}
	message := accioObject{"role": "assistant", "content": d.text.String()}
	if d.thought.Len() > 0 {
		message["reasoning_content"] = d.thought.String()
	}
	if len(tools) > 0 {
		message["tool_calls"] = tools
		if d.text.Len() == 0 {
			message["content"] = nil
		}
	}
	out := accioObject{
		"object": "chat.completion", "id": d.id, "model": d.model, "created": d.created,
		"choices": []accioObject{{"index": 0, "message": message, "finish_reason": d.finish}},
	}
	if len(d.usage) > 0 {
		out["usage"] = d.usage.result()
	}
	return json.NewEncoder(&d.buf).Encode(out)
}

func (d *accioDecoder) pump() error {
	for d.ctx.Err() == nil && d.scan.Scan() {
		line, ok := bytes.CutPrefix(d.scan.Bytes(), []byte("data:"))
		line = bytes.TrimSpace(line)
		if !ok || len(line) == 0 {
			continue
		}
		if bytes.Equal(line, []byte("[DONE]")) {
			if d.finish == "" {
				d.finish = "stop"
			}
			break
		}
		if err := d.frame(line); err != nil {
			return err
		}
		if d.buf.Len() > 0 {
			return nil
		}
	}
	if d.ctx.Err() != nil || d.scan.Err() != nil || d.remaining.N == 0 {
		return errAccioOutput
	}
	if err := d.finalize(); err != nil {
		return errAccioOutput
	}
	return io.EOF
}

func (d *accioDecoder) Read(p []byte) (int, error) {
	if d.buf.Len() == 0 && d.err == nil {
		d.err = d.pump()
		if d.err != nil {
			_ = d.Close()
			if d.err != io.EOF {
				d.buf.Reset()
				_, _ = d.buf.WriteString("data: {\"error\":{\"message\":\"provider_unavailable\",\"type\":\"server_error\"}}\n\n")
			}
		}
	}
	if d.buf.Len() > 0 {
		return d.buf.Read(p)
	}
	return 0, d.err
}

func accioResponse(ctx context.Context, body io.ReadCloser, model string, stream bool) (*http.Response, error) {
	if body == nil {
		return nil, errAccioOutput
	}
	reader := &io.LimitedReader{R: body, N: 64 << 20}
	d := &accioDecoder{
		ctx: ctx, remaining: reader, scan: bufio.NewScanner(reader), stream: stream,
		id: "chatcmpl-" + accioID(), model: model, created: time.Now().Unix(),
		usage: accioUsage{}, byID: map[string]*accioCall{},
	}
	d.scan.Buffer(make([]byte, 32<<10), 8<<20)
	d.closeBody = sync.OnceFunc(func() { _ = body.Close() })
	d.stop = context.AfterFunc(ctx, d.closeBody)
	// Prime before handing the response to the handler, which commits headers
	// immediately. Errors after the first delta get a sanitized SSE error only.
	d.err = d.pump()
	if d.err != nil {
		_ = d.Close()
	}
	if d.err != nil && d.err != io.EOF {
		return nil, errAccioOutput
	}
	media, size := "application/json", int64(d.buf.Len())
	if stream {
		media, size = "text/event-stream", -1
	}
	return &http.Response{
		StatusCode: http.StatusOK, Status: "200 OK",
		Header: http.Header{"Content-Type": {media}}, ContentLength: size, Body: d,
	}, nil
}
