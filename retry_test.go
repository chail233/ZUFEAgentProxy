package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"
)

func sendChat(t *testing.T, input string, upstream http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	gateway := testGateway(t, upstream, newChatTransformer)
	req := httptest.NewRequest("POST", "/v1/chat/completions?trace=1", strings.NewReader(input))
	req.Header.Set("Authorization", "Bearer client-key")
	w := httptest.NewRecorder()
	gateway.ServeHTTP(w, req)
	return w
}

func TestTolerantToolFormats(t *testing.T) {
	const encoded = `<tool_call>{"name":"weather","arguments":"{\"city\":\"杭州\"}"}</tool_call>`
	for _, text := range []string{
		"```xml\n" + weatherCall + "\n```",
		"```\r\n" + encoded + "\r\n```",
		"<tool_call>\n```json\n" + `{"name":"weather","arguments":{"city":"杭州"}}` + "\n```\n</tool_call>",
		encoded,
	} {
		var count atomic.Int32
		w := sendChat(t, weatherRequest, func(w http.ResponseWriter, _ *http.Request) {
			count.Add(1)
			w.Write(modelAnswer(text))
		})
		args := gjson.Get(w.Body.String(), "choices.0.message.tool_calls.0.function.arguments").Str
		if w.Code != 200 || args != `{"city":"杭州"}` || count.Load() != 1 {
			t.Errorf("input %q: attempts %d, response %d %s", text, count.Load(), w.Code, w.Body)
		}
	}
}

func TestCorrectToolCallTwice(t *testing.T) {
	var count atomic.Int32
	const missing = `<tool_call>{"name":"weather","arguments":{}}</tool_call>`
	const broken = `<tool_call>not JSON</tool_call>`
	w := sendChat(t, weatherRequest, func(w http.ResponseWriter, r *http.Request) {
		n := int(count.Add(1))
		raw, err := io.ReadAll(r.Body)
		req := gjson.ParseBytes(raw)
		if err != nil || int64(len(raw)) != r.ContentLength || r.RequestURI != "/api/v1/chat/completions?trace=1" || r.Header.Get("Authorization") != "Bearer client-key" {
			t.Errorf("invalid replay, attempt %d", n)
		}
		messages := req.Get("messages").Array()
		if len(messages) < 2 || messages[1].Get("content").Str != "杭州天气？" || strings.Count(messages[0].Get("content").Str, "可用工具：") != 1 || req.Get("tools").Exists() || req.Get("vendor").Raw != "1234567890123456789" {
			t.Errorf("request lost context: %s", raw)
			return
		}
		if n > 1 {
			if len(messages) != 4 || messages[2].Get("role").Str != "assistant" || messages[3].Get("role").Str != "system" {
				t.Errorf("bad correction history: %s", raw)
				return
			}
			hint := messages[3].Get("content").Str
			if !strings.Contains(hint, "<tool_call>") || n == 2 && (!strings.Contains(hint, "city") || messages[2].Get("content").Str != missing) || n == 3 && (!strings.Contains(hint, "JSON") || messages[2].Get("content").Str != broken) {
				t.Errorf("incorrect feedback: %s", raw)
			}
		}
		w.Header().Set("X-Attempt", strconv.Itoa(n))
		switch n {
		case 1:
			w.Write(modelAnswer(missing))
		case 2:
			w.Write(modelAnswer(broken))
		default:
			w.Write(modelAnswer(weatherCall))
		}
	})
	if count.Load() != 3 || w.Code != 200 || w.Header().Get("X-Attempt") != "3" || gjson.Get(w.Body.String(), "choices.0.finish_reason").Str != "tool_calls" || strings.Contains(w.Body.String(), "not JSON") {
		t.Fatalf("attempts %d, response %d %s", count.Load(), w.Code, w.Body)
	}
}

func TestToolRetryLimit(t *testing.T) {
	for _, text := range []string{
		"<tool_call>private", strings.Replace(weatherCall, "weather", "unknown", 1),
		strings.Replace(weatherCall, `"杭州"`, "42", 1), weatherCall + weatherCall, "missing required call",
	} {
		var count atomic.Int32
		w := sendChat(t, strings.Replace(weatherRequest, `"auto"`, `"required"`, 1), func(w http.ResponseWriter, _ *http.Request) {
			count.Add(1)
			w.Write(modelAnswer(text))
		})
		if count.Load() != 3 || w.Code != 502 || gjson.Get(w.Body.String(), "error.type").Str != "invalid_tool_call" || strings.Contains(w.Body.String(), "private") {
			t.Errorf("input %q, attempts %d, response %d %s", text, count.Load(), w.Code, w.Body)
		}
	}
}

func TestStopsOnHTTPErrorDuringCorrection(t *testing.T) {
	var count atomic.Int32
	w := sendChat(t, weatherRequest, func(w http.ResponseWriter, _ *http.Request) {
		if count.Add(1) == 1 {
			w.Write(modelAnswer("<tool_call>{"))
			return
		}
		w.Header().Set("Retry-After", "10")
		w.WriteHeader(429)
		io.WriteString(w, "busy")
	})
	if count.Load() != 2 || w.Code != 429 || w.Body.String() != "busy" || w.Header().Get("Retry-After") != "10" {
		t.Fatalf("attempts %d, response %d %s", count.Load(), w.Code, w.Body)
	}
}

func TestCancelBeforeToolRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var count atomic.Int32
	gateway := testGateway(t, func(w http.ResponseWriter, _ *http.Request) {
		count.Add(1)
		w.Write(modelAnswer("<tool_call>{"))
	}, func() Transformer {
		tr := newChatTransformer()
		return testTransformer{
			request: func(body []byte) ([]byte, error) { return tr.TransformRequest(ctx, body) },
			response: func(body []byte) ([]byte, error) {
				result, err := tr.TransformResponse(ctx, body)
				cancel()
				return result, err
			},
		}
	})
	r := httptest.NewRequestWithContext(ctx, "POST", "/v1/chat/completions", strings.NewReader(weatherRequest))
	gateway.ServeHTTP(httptest.NewRecorder(), r)
	if count.Load() != 1 {
		t.Fatalf("expected only the original request, got %d", count.Load())
	}
}

func TestNoToolRetryForUnrelatedResponses(t *testing.T) {
	for _, tc := range []struct {
		code, want int
		reply      string
	}{
		{200, 200, string(modelAnswer("ordinary text"))},
		{200, 200, string(modelAnswer("示例：\n```xml\n" + weatherCall + "\n```"))},
		{200, 502, "not a response object"},
		{401, 401, "unauthorized"},
		{429, 429, "rate limit"},
		{500, 500, "failure"},
	} {
		var count atomic.Int32
		w := sendChat(t, weatherRequest, func(w http.ResponseWriter, _ *http.Request) {
			count.Add(1)
			w.WriteHeader(tc.code)
			io.WriteString(w, tc.reply)
		})
		if count.Load() != 1 || w.Code != tc.want || (tc.code == tc.want && w.Body.String() != tc.reply) {
			t.Errorf("input %q, attempts %d, response %d %s", tc.reply, count.Load(), w.Code, w.Body)
		}
	}
}
