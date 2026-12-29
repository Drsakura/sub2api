package managedbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func codecValue[T any](t *testing.T, value any) T {
	t.Helper()
	v, ok := value.(T)
	if !ok {
		t.Fatalf("unexpected value type %T, want %T", value, v)
	}
	return v
}

func TestAccioCodecRequest(t *testing.T) {
	request := `{
	 "team_id":"other","token":"untrusted","model":"other","temperature":0,
	 "max_completion_tokens":50,"max_tokens":10,"stop":"!",
	 "messages":[
	  {"role":"system","content":"first"},
	  {"role":"developer","content":[{"type":"text","text":"second"}]},
	  {"role":"user","content":"hi"},
	  {"role":"assistant","content":null,"tool_calls":[
	    {"id":"1","function":{"name":"a","arguments":"{\"filePath\":\"test\"}"}},
	    {"id":"2","function":{"name":"b"}}]},
	  {"role":"tool","tool_call_id":"1","content":[{"type":"text","text":"ok"},
	    {"type":"image_url","image_url":{"url":"data:image/png;base64,eA=="}}]},
	  {"role":"tool","tool_call_id":"2","content":"result"}],
	 "tools":[{"type":"function","function":{"name":"a","parameters":{"properties":{"filePath":{"type":"string"}}}}}]
	}`
	m, err := accioRequest([]byte(request), "wire-model", "bound")
	if err != nil {
		t.Fatal(err)
	}
	if m["model"] != "wire-model" || m["team_id"] != "bound" || m["token"] != nil || m["request_id"] != m["user_request_id"] || m["message_id"] == m["request_id"] {
		t.Fatal("caller could override binding, or invalid identifiers")
	}
	if m["system_instruction"] != "first\n\nsecond" || m["temperature"] != 0.0 || m["max_output_tokens"] != 50 || codecValue[[]string](t, m["stop_sequences"])[0] != "!" {
		t.Fatal("incorrect generation options")
	}
	tool := codecValue[[]accioObject](t, m["tools"])[0]
	if !strings.Contains(codecValue[string](t, tool["parameters_json"]), "filePath") {
		t.Fatal("schema changed")
	}
	items := codecValue[[]accioObject](t, m["contents"])
	part := func(i int, key string) accioObject {
		first := codecValue[[]accioObject](t, items[i]["parts"])[0]
		return codecValue[accioObject](t, first[key])
	}
	if len(items) != 5 || items[1]["role"] != "model" || !strings.Contains(codecValue[string](t, part(1, "function_call")["args_json"]), "filePath") {
		t.Fatalf("invalid contents: %v", items)
	}
	for i, name := range []string{"a", "b"} {
		if part(i+2, "function_response")["name"] != name {
			t.Error("lost tool pairing")
		}
	}
	if part(4, "inline_data")["mime_type"] != "image/png" {
		t.Error("tool image not deferred")
	}
}

func TestAccioCodecRequestValidation(t *testing.T) {
	const input = `{"messages":[{"role":"user","content":"hi"}]}`
	for _, tc := range []struct{ body, model, team string }{
		{input, "m", " "}, {input, "", "t"}, {`{}`, "m", "t"},
		{`{"messages":[{"role":"tool","tool_call_id":"unknown"}]}`, "m", "t"},
		{`{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.com/image.png"}}]}]}`, "m", "t"},
		{`{"messages":[{"role":"user","content":"ok"}],"max_tokens":0}`, "m", "t"},
	} {
		if _, err := accioRequest([]byte(tc.body), tc.model, tc.team); err == nil {
			t.Errorf("accepted %v", tc)
		}
	}
}

type accioTestBody struct {
	io.Reader
	closed atomic.Int32
}

func (b *accioTestBody) Close() error { b.closed.Add(1); return nil }

const accioTestText = `data: {"content":{"parts":[{"text":"reason","thought":true},{"text":"你好"}]},"usage_metadata":{"prompt_token_count":10,"cached_content_token_count":6}}` + "\r\n\r\n"
const accioTestEnd = `data: {"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":4,"thoughtsTokenCount":2},"raw_response_json":"{\"amazon-bedrock-invocationMetrics\":{\"cacheWriteInputTokenCount\":9}}","turnComplete":true}`
const accioTestTools = `data: {"function_call":{"name":"read","id":"a","args_json":"{\"n\":"}}

data: {"content":{"parts":[{"functionCall":{"id":"a","argsJson":"1}"}},{"functionCall":{"name":"echo","id":"b","argsJson":"{\"v\":1}"}}]}}

data: {"functionCall":{"name":"echo","id":"b","argsJson":"{\"v\":1}"}}
`

func TestAccioCodecCompletions(t *testing.T) {
	for _, stream := range []bool{false, true} {
		b := &accioTestBody{Reader: strings.NewReader(": keepalive\n" + accioTestText + accioTestTools + accioTestEnd)}
		r, err := accioResponse(t.Context(), b, "visible", stream)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil || b.closed.Load() != 1 || r.StatusCode != 200 {
			t.Fatalf("unexpected read/close: %v, %d", err, b.closed.Load())
		}
		if stream {
			if r.Header.Get("Content-Type") != "text/event-stream" || !bytes.HasSuffix(data, []byte("data: [DONE]\n\n")) {
				t.Fatalf("bad SSE: %s", data)
			}
			for _, line := range strings.Split(string(data), "\n") {
				if line != "" && line != "data: [DONE]" && !json.Valid([]byte(strings.TrimPrefix(line, "data: "))) {
					t.Errorf("invalid SSE line: %s", line)
				}
			}
		} else if r.Header.Get("Content-Type") != "application/json" || !json.Valid(data) || int64(len(data)) != r.ContentLength {
			t.Fatalf("bad completion: %s", data)
		}
		for _, want := range []string{`"model":"visible"`, `"role":"assistant"`, `"reasoning_content":"reason"`, `"content":"你好"`, `"finish_reason":"tool_calls"`, `"arguments":"{\"n\":1}"`, `"arguments":"{\"v\":1}"`, `"prompt_tokens":10`, `"total_tokens":14`, `"cached_tokens":6`, `"cache_write_tokens":9`, `"reasoning_tokens":2`} {
			if !bytes.Contains(data, []byte(want)) {
				t.Errorf("missing %s: %s", want, data)
			}
		}
	}
}

func TestAccioCodecIncompleteAndPrivateErrors(t *testing.T) {
	for _, raw := range []string{"", `data: {"turn_complete":true}`, `data: broken`, `data: {"error_code":402,"error_message":"sensitive"}`, `data: {"function_call":{"name":"bad","args_json":"{"},"turn_complete":true}`} {
		for _, stream := range []bool{false, true} {
			b := &accioTestBody{Reader: strings.NewReader(raw)}
			r, err := accioResponse(t.Context(), b, "model", stream)
			if r != nil || !errors.Is(err, errAccioOutput) || b.closed.Load() != 1 {
				t.Fatalf("failed to reject bad first event: %v", err)
			}
		}
	}
	for _, suffix := range []string{"", `data: {"errorCode":"429","errorMessage":"sensitive"}`, `data: {"error":"sensitive"}`, `data: {`} {
		for _, stream := range []bool{false, true} {
			b := &accioTestBody{Reader: strings.NewReader(accioTestText + suffix)}
			r, err := accioResponse(t.Context(), b, "m", stream)
			if stream {
				if err != nil {
					t.Fatal(err)
				}
				var data []byte
				data, err = io.ReadAll(r.Body)
				s := string(data)
				if strings.Contains(s, "sensitive") || strings.Contains(s, "[DONE]") || !strings.Contains(s, "provider_unavailable") {
					t.Errorf("bad terminal SSE: %s", s)
				}
			}
			if !errors.Is(err, errAccioOutput) || b.closed.Load() != 1 {
				t.Error("truncated stream counted as complete")
			}
		}
	}
}

func TestAccioCodecLengthStopAndEarlyClose(t *testing.T) {
	for _, tc := range []struct{ wire, want string }{
		{`data: {"finish_reason":"MAX_TOKENS"}`, `"finish_reason":"length"`},
		{accioTestText + `data: [DONE]`, `"finish_reason":"stop"`},
		{accioTestTools + accioTestEnd, `"content":null`},
	} {
		r, err := accioResponse(t.Context(), io.NopCloser(strings.NewReader(tc.wire)), "m", false)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil || !strings.Contains(string(data), tc.want) {
			t.Fatalf("want %s; got %s", tc.want, data)
		}
	}
	b := &accioTestBody{Reader: strings.NewReader(accioTestText)}
	r, err := accioResponse(t.Context(), b, "m", true)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Body.Close()
	_ = r.Body.Close()
	if b.closed.Load() != 1 {
		t.Error("downstream close did not free the upstream exactly once")
	}
}

func TestAccioCodecFirstDeltaAndCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	in, out := io.Pipe()
	defer func() { _ = out.Close() }()
	result := make(chan error, 1)
	first := make(chan string, 1)
	go func() {
		r, err := accioResponse(ctx, in, "m", true)
		if err == nil {
			defer func() { _ = r.Body.Close() }()
			reader := bufio.NewReader(r.Body)
			line, _ := reader.ReadString('\n')
			first <- line
			_, err = io.ReadAll(reader)
		}
		result <- err
	}()
	if _, err := io.WriteString(out, accioTestText); err != nil {
		t.Fatal(err)
	}
	select {
	case line := <-first:
		if !strings.Contains(line, "reasoning_content") {
			t.Fatal("missing first delta")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stream blocked before terminal frame")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, errAccioOutput) {
			t.Fatalf("cancel should not succeed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancel did not release pending stream")
	}
}
