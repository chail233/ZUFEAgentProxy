package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"
)

func readChunks(t *testing.T, w *httptest.ResponseRecorder) []gjson.Result {
	t.Helper()
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("expected SSE, got %d %v %s", w.Code, w.Header(), w.Body)
	}
	body, ok := strings.CutSuffix(w.Body.String(), "data: [DONE]\n\n")
	if !ok {
		t.Fatalf("missing end marker: %s", w.Body)
	}
	var chunks []gjson.Result
	for _, event := range strings.Split(strings.TrimSuffix(body, "\n\n"), "\n\n") {
		payload, ok := strings.CutPrefix(event, "data: ")
		if !ok || strings.ContainsAny(payload, "\r\n") || !gjson.Valid(payload) ||
			gjson.Get(payload, "object").Str != "chat.completion.chunk" {
			t.Fatalf("invalid event: %q", event)
		}
		chunks = append(chunks, gjson.Parse(payload))
	}
	return chunks
}

func TestStreamCompleteAnswer(t *testing.T) {
	const input = `{"stream":true,"stream_options":{"include_usage":true},"messages":[]}`
	w := sendChat(t, input, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != `{"stream":false,"messages":[]}` || r.Header.Get("Accept") != "application/json" {
			t.Errorf("unexpected upstream request: %s %v", body, err)
		}
		w.Header().Set("ETag", "old")
		io.WriteString(w, `{
			"id":"reply","object":"chat.completion","model":"test","created":123,"vendor":1234567890123456789,
			"choices":[
				{"message":{"role":"assistant","content":"你好\n\ndata: [DONE]","reasoning_content":"思考"},"finish_reason":"stop"},
				{"index":3,"message":{"role":"assistant","content":"partial"},"finish_reason":"length"}
			],"usage":{"total_tokens":33}
		}`)
	})
	chunks := readChunks(t, w)
	if len(chunks) != 2 || w.Header().Get("ETag") != "" {
		t.Fatalf("unexpected stream: %v %s", w.Header(), w.Body)
	}
	first := chunks[0]
	if first.Get("id").Str != "reply" || first.Get("model").Str != "test" || first.Get("created").Int() != 123 ||
		first.Get("vendor").Raw != "1234567890123456789" || first.Get("choices.0.message").Exists() ||
		first.Get("choices.0.delta.content").Str != "你好\n\ndata: [DONE]" || first.Get("choices.0.delta.role").Str != "assistant" ||
		first.Get("choices.0.delta.reasoning_content").Str != "思考" || first.Get("choices.0.index").Raw != "0" ||
		first.Get("choices.1.index").Int() != 3 || first.Get("choices.1.finish_reason").Str != "length" ||
		first.Get("usage").Raw != "null" || chunks[1].Get("choices").Raw != "[]" ||
		chunks[1].Get("usage.total_tokens").Int() != 33 || chunks[1].Get("id").Str != "reply" {
		t.Fatalf("incorrect chunks: %s", w.Body)
	}
}

func TestStreamParallelToolsAfterRetry(t *testing.T) {
	var attempts atomic.Int32
	input := strings.Replace(weatherRequest, `"parallel_tool_calls":false`, `"stream":true`, 1)
	w := sendChat(t, input, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if gjson.GetBytes(body, "stream").Raw != "false" {
			t.Errorf("streaming upstream: %s", body)
		}
		if attempts.Add(1) == 1 {
			w.Write(modelAnswer("<tool_call>invalid"))
			return
		}
		w.Write(modelAnswer(weatherCall + "\n" + strings.Replace(weatherCall, "杭州", "上海", 1)))
	})
	chunks := readChunks(t, w)
	if len(chunks) != 1 || attempts.Load() != 2 || chunks[0].Get("usage").Exists() ||
		chunks[0].Get("choices.0.finish_reason").Str != "tool_calls" || strings.Contains(w.Body.String(), "invalid") {
		t.Fatalf("unexpected tool stream: %s", w.Body)
	}
	calls := chunks[0].Get("choices.0.delta.tool_calls").Array()
	if len(calls) != 2 || calls[0].Get("index").Raw != "0" || calls[1].Get("index").Raw != "1" ||
		calls[0].Get("id").Str == calls[1].Get("id").Str || calls[0].Get("function.name").Str != "weather" ||
		calls[1].Get("function.arguments").Str != `{"city":"上海"}` {
		t.Fatalf("incorrect tool deltas: %s", w.Body)
	}
}

func TestStreamErrorsStayHTTP(t *testing.T) {
	for _, tc := range []struct {
		status, want int
		body         string
	}{
		{429, 429, `{"error":"busy"}`},
		{200, 502, `{"choices":[]}`},
		{200, 502, `{"choices":[{}]}`},
		{200, 502, string(modelAnswer("<tool_call>invalid"))},
	} {
		input := strings.Replace(weatherRequest, "{", `{"stream":true,`, 1)
		w := sendChat(t, input, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			io.WriteString(w, tc.body)
		})
		if w.Code != tc.want || strings.Contains(w.Body.String(), "data:") || !gjson.Get(w.Body.String(), "error").Exists() {
			t.Errorf("unexpected error: %d %s", w.Code, w.Body)
		}
	}
}
