package managedbridge

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"
)

func buddyJSON(v any) (*http.Response, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(data)), ContentLength: int64(len(data))}, nil
}

type buddyTool struct {
	Index    int    `json:"index,omitempty"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}
type buddyChoice struct {
	text, reason strings.Builder
	tools        map[int]*buddyTool
	finish       string
}

// WorkBuddy streams chat completions. Require a terminal choice for every
// index before returning a non-stream response, preserving usage and tool calls.
func collectBuddy(r io.Reader) (*http.Response, error) {
	limit := &io.LimitedReader{R: r, N: 16 << 20}
	sc := bufio.NewScanner(limit)
	sc.Buffer(make([]byte, 32<<10), 2<<20)
	result := map[string]any{"object": "chat.completion"}
	choices := make(map[int]*buddyChoice)
	for sc.Scan() {
		line, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		line = strings.TrimSpace(line)
		if line == "[DONE]" {
			break
		}
		if line == "" {
			continue
		}
		var event struct {
			ID, Model    string
			Created      int64
			Error, Usage json.RawMessage
			Choices      []struct {
				Index  int
				Finish string `json:"finish_reason"`
				Delta  struct {
					Content string
					Reason  string      `json:"reasoning_content"`
					Tools   []buddyTool `json:"tool_calls"`
				}
			}
		}
		if json.Unmarshal([]byte(line), &event) != nil || len(event.Error) > 0 && string(event.Error) != "null" {
			return nil, errBuddy
		}
		if event.ID != "" {
			result["id"] = event.ID
		}
		if event.Model != "" {
			result["model"] = event.Model
		}
		if event.Created != 0 {
			result["created"] = event.Created
		}
		if len(event.Usage) > 0 && string(event.Usage) != "null" {
			result["usage"] = event.Usage
		}
		for _, part := range event.Choices {
			c := choices[part.Index]
			if c == nil {
				c = &buddyChoice{tools: map[int]*buddyTool{}}
				choices[part.Index] = c
			}
			_, _ = c.text.WriteString(part.Delta.Content)
			_, _ = c.reason.WriteString(part.Delta.Reason)
			if part.Finish != "" {
				c.finish = part.Finish
			}
			for _, t := range part.Delta.Tools {
				call := c.tools[t.Index]
				if call == nil {
					call = &buddyTool{Type: "function"}
					c.tools[t.Index] = call
				}
				if t.ID != "" {
					call.ID = t.ID
				}
				call.Function.Name += t.Function.Name
				call.Function.Arguments += t.Function.Arguments
			}
		}
	}
	if sc.Err() != nil || limit.N == 0 || len(choices) == 0 {
		return nil, errBuddy
	}
	var ids []int
	for i := range choices {
		ids = append(ids, i)
	}
	sort.Ints(ids)
	var out []map[string]any
	for _, id := range ids {
		c := choices[id]
		if c.finish == "" {
			return nil, errBuddy
		}
		msg := map[string]any{"role": "assistant", "content": c.text.String()}
		if c.reason.Len() > 0 {
			msg["reasoning_content"] = c.reason.String()
		}
		if len(c.tools) > 0 {
			calls := make([]*buddyTool, len(c.tools))
			for i := range calls {
				if c.tools[i] == nil || c.tools[i].ID == "" || c.tools[i].Function.Name == "" {
					return nil, errBuddy
				}
				calls[i] = c.tools[i]
			}
			msg["tool_calls"] = calls
		}
		out = append(out, map[string]any{"index": id, "message": msg, "finish_reason": c.finish})
	}
	result["choices"] = out
	return buddyJSON(result)
}
