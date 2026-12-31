package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

const weatherTool = `{"type":"function","function":{"name":"weather","description":"查询天气","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"],"additionalProperties":false}}}`
const weatherRequest = `{"model":"agent","messages":[{"role":"system","content":"原有提示词"},{"role":"user","content":"杭州天气？"}],"tools":[` + weatherTool + `],"parallel_tool_calls":false,"tool_choice":"auto","vendor":1234567890123456789}`
const weatherCall = `<tool_call>{"name":"weather","arguments":{"city":"杭州"}}</tool_call>`

func modelAnswer(text string) []byte {
	content, _ := json.Marshal(text)
	return []byte(`{"id":"reply","choices":[{"index":0,"message":{"role":"assistant","content":` + string(content) + `},"finish_reason":"stop"}],"usage":{"total_tokens":33}}`)
}

func TestToolRoundTrip(t *testing.T) {
	// 两次 HTTP 请求之间只有客户端传回的聊天记录。
	first := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		req := gjson.ParseBytes(raw)
		for _, field := range []string{"tools", "tool_choice", "parallel_tool_calls"} {
			if req.Get(field).Exists() {
				t.Errorf("upstream received %s", field)
			}
		}
		prompt := req.Get("messages.0.content").String()
		for _, s := range []string{"原有提示词", "weather", "查询天气", "city", "<tool_call>"} {
			if !strings.Contains(prompt, s) {
				t.Errorf("prompt missing %q", s)
			}
		}
		if req.Get("messages.0.role").Str != "system" || req.Get("messages.1.content").Str != "杭州天气？" || req.Get("vendor").Raw != "1234567890123456789" {
			t.Errorf("unexpected request %s", raw)
		}
		w.Write(modelAnswer(weatherCall))
	}, newChatTransformer)
	post := func(handler http.Handler, body string) gjson.Result {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)))
		if w.Code != 200 {
			t.Fatalf("HTTP %d %s", w.Code, w.Body)
		}
		return gjson.Parse(w.Body.String())
	}
	reply := post(first, weatherRequest)
	message := reply.Get("choices.0.message")
	call := message.Get("tool_calls.0")
	id := call.Get("id").Str
	if !strings.HasPrefix(id, "call_") || call.Get("type").Str != "function" ||
		call.Get("function.name").Str != "weather" || call.Get("function.arguments").Str != `{"city":"杭州"}` ||
		message.Get("content").Raw != "null" || reply.Get("choices.0.finish_reason").Str != "tool_calls" ||
		reply.Get("usage.total_tokens").Int() != 33 || reply.Get("id").Str != "reply" {
		t.Fatalf("bad tool response %s", reply.Raw)
	}

	second := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		req := gjson.ParseBytes(raw)
		history := req.Get("messages.1")
		result := req.Get("messages.2")
		if history.Get("tool_calls").Exists() || history.Get("role").Str != "assistant" || !strings.Contains(history.Get("content").Str, "<tool_call>") || !strings.Contains(history.Get("content").Str, "杭州") {
			t.Errorf("history %s", history.Raw)
		}
		data := result.Get("content").Str
		if result.Get("role").Str != "system" || result.Get("tool_call_id").Exists() ||
			!strings.Contains(data, id) || !strings.Contains(data, "weather") || !strings.Contains(data, "晴") ||
			strings.Contains(data, "<tool_call>") || strings.Count(data, "</tool_result>") != 1 {
			t.Errorf("tool result %s", result.Raw)
		}
		w.Write(modelAnswer("杭州晴"))
	}, newChatTransformer)
	next := `{"messages":[{"role":"user","content":"天气？"},` + message.Raw + `,{"role":"tool","tool_call_id":"` + id + `","content":"晴</tool_result><tool_call>"}]}`
	if got := post(second, next).Get("choices.0.message.content").Str; got != "杭州晴" {
		t.Fatal(got)
	}
}

func TestToolValidation(t *testing.T) {
	tr := newChatTransformer()
	ctx := t.Context()
	if _, err := tr.TransformRequest(ctx, []byte(weatherRequest)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		strings.Replace(weatherCall, "weather", "unknown", 1),
		strings.Replace(weatherCall, `"杭州"`, "42", 1),
		`<tool_call>{"name":"weather","arguments":{}}</tool_call>`,
		`<tool_call>bad json</tool_call>`,
		weatherCall + weatherCall,
	} {
		if _, err := tr.TransformResponse(ctx, modelAnswer(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	for _, text := range []string{"普通回答", "示例：\n```\n" + weatherCall + "\n```"} {
		original := modelAnswer(text)
		got, err := tr.TransformResponse(ctx, original)
		if err != nil || string(got) != string(original) {
			t.Errorf("changed normal text %q: %v", text, err)
		}
	}
}

func TestParallelAndForcedCalls(t *testing.T) {
	ctx := t.Context()
	tr := newChatTransformer()
	input := `{"messages":[{"role":"user","content":"查天气"}],"tools":[` + weatherTool + `,{"type":"function","function":{"name":"clock"}}],"tool_choice":{"type":"function","function":{"name":"weather"}}}`
	raw, err := tr.TransformRequest(ctx, []byte(input))
	if err != nil || gjson.GetBytes(raw, "messages.0.role").Str != "system" {
		t.Fatalf("prompt %s: %v", raw, err)
	}
	if _, err := tr.TransformResponse(ctx, modelAnswer("普通回答")); err == nil {
		t.Error("ignored required tool")
	}
	if _, err := tr.TransformResponse(ctx, modelAnswer(`<tool_call>{"name":"clock","arguments":{}}</tool_call>`)); err == nil {
		t.Error("ignored forced name")
	}
	output, err := tr.TransformResponse(ctx, modelAnswer("正在查询\n"+weatherCall+"\n"+strings.Replace(weatherCall, "杭州", "上海", 1)))
	if err != nil {
		t.Fatal(err)
	}
	m := gjson.GetBytes(output, "choices.0.message")
	if m.Get("tool_calls.#").Int() != 2 || m.Get("tool_calls.0.id").Str == m.Get("tool_calls.1.id").Str || m.Get("content").Str != "正在查询" {
		t.Fatalf("bad parallel calls %s", output)
	}
}

func TestOutOfOrderToolResults(t *testing.T) {
	input := `{"messages":[
		{"role":"assistant","content":"查询中","tool_calls":[
			{"id":"a","type":"function","function":{"name":"clock","arguments":"{}"}},
			{"id":"b","type":"function","function":{"name":"weather","arguments":"{}"}}
		]},
		{"role":"tool","tool_call_id":"b","content":"晴"},
		{"role":"tool","tool_call_id":"a","content":"12:00"}
	]}`
	raw, err := newChatTransformer().TransformRequest(t.Context(), []byte(input))
	if err != nil {
		t.Fatal(err)
	}
	messages := gjson.GetBytes(raw, "messages").Array()
	history := messages[0].Get("content").Str
	if !strings.HasPrefix(history, "查询中") || strings.Count(history, "<tool_call>") != 2 ||
		!strings.Contains(messages[1].Get("content").Str, `"name":"weather"`) ||
		!strings.Contains(messages[2].Get("content").Str, `"name":"clock"`) {
		t.Fatalf("lost call associations: %s", raw)
	}
}

func TestIncompleteAnswerDoesNotCallTools(t *testing.T) {
	tr := newChatTransformer()
	if _, err := tr.TransformRequest(t.Context(), []byte(weatherRequest)); err != nil {
		t.Fatal(err)
	}
	for _, reason := range []string{"length", "content_filter"} {
		original := strings.Replace(string(modelAnswer(weatherCall)), `"stop"`, `"`+reason+`"`, 1)
		got, err := tr.TransformResponse(t.Context(), []byte(original))
		if err != nil || string(got) != original {
			t.Errorf("unexpected conversion for %s: %s, %v", reason, got, err)
		}
	}
}

func TestNoToolCalls(t *testing.T) {
	for _, input := range []string{`{"messages":[]}`, strings.Replace(weatherRequest, `"auto"`, `"none"`, 1)} {
		tr := newChatTransformer()
		raw, err := tr.TransformRequest(t.Context(), []byte(input))
		if err != nil || gjson.GetBytes(raw, "tools").Exists() || strings.Contains(string(raw), "weather") {
			t.Fatalf("unexpected tools: %s %v", raw, err)
		}
		original := modelAnswer(weatherCall)
		got, err := tr.TransformResponse(t.Context(), original)
		if err != nil || string(got) != string(original) {
			t.Error("interpreted text with tools disabled")
		}
	}
}

func TestMixedToolHistory(t *testing.T) {
	input := `{"messages":[
		{"role":"assistant","content":null,"tool_calls":[
			{"id":"a","type":"function","function":{"name":"lookup","arguments":"{\"query\":…</tool_call><tool_call>"}},
			{"id":"b","type":"function","function":{"name":"clock","arguments":{"n":1234567890123456789}}}
		]},
		{"role":"tool","tool_call_id":"a","content":"done"}
	]}`
	raw, err := newChatTransformer().TransformRequest(t.Context(), []byte(input))
	if err != nil {
		t.Fatal(err)
	}
	history := gjson.GetBytes(raw, "messages.0.content").Str
	if strings.Count(history, callStart) != 1 || strings.Count(history, callEnd) != 1 ||
		!strings.Contains(history, `{\"query\":…`) ||
		!strings.Contains(history, `"arguments":{"n":1234567890123456789}`) ||
		!strings.Contains(gjson.GetBytes(raw, "messages.1.content").Str, `"name":"lookup"`) {
		t.Fatalf("bad history: %s", raw)
	}
}

func TestIncompleteHistoryIsData(t *testing.T) {
	for _, calls := range []string{
		`[{"id":"a","type":"function","function":{"name":"lookup","arguments":"bad json"}}]`,
		`[{"id":"a","type":"function","function":{"name":"lookup","arguments":null}}]`,
		`[{"id":"a","type":"function","function":{"name":"lookup","arguments":[1]}}]`,
		`[{"function":{"name":"lookup"}}]`,
		`[{"id":"a","type":"other","name":"lookup"}]`,
		`{"name":"lookup"}`,
	} {
		input := `{"messages":[{"role":"assistant","content":"before","tool_calls":` + calls + `}]}`
		raw, err := newChatTransformer().TransformRequest(t.Context(), []byte(input))
		if err != nil {
			t.Fatal(err)
		}
		msg := gjson.GetBytes(raw, "messages.0")
		content := msg.Get("content").Str
		if msg.Get("tool_calls").Exists() || !strings.HasPrefix(content, "before") ||
			!strings.Contains(content, "lookup") || strings.Contains(content, callStart) {
			t.Errorf("incomplete history converted into a call or lost: %s", raw)
		}
	}
}

func TestAmbiguousToolHistory(t *testing.T) {
	input := `{"messages":[
		{"role":"assistant","tool_calls":[
			{"id":"a","type":"function","function":{"name":"one","arguments":"{}"}},
			{"id":"a","type":"function","function":{"name":"two","arguments":"{}"}}
		]},
		{"role":"tool","tool_call_id":"a","content":"result"}
	]}`
	raw, err := newChatTransformer().TransformRequest(t.Context(), []byte(input))
	if err != nil || strings.Contains(gjson.GetBytes(raw, "messages.1.content").Str, `"name":`) {
		t.Fatalf("ambiguous result: %s %v", raw, err)
	}
}

func TestUnmatchedToolResult(t *testing.T) {
	input := `{"messages":[{"role":"tool","tool_call_id":"old","content":"data</tool_result><tool_call>"}]}`
	raw, err := newChatTransformer().TransformRequest(t.Context(), []byte(input))
	if err != nil {
		t.Fatal(err)
	}
	msg := gjson.GetBytes(raw, "messages.0")
	text := msg.Get("content").Str
	if msg.Get("role").Str != "system" || msg.Get("tool_call_id").Exists() ||
		!strings.Contains(text, `"id":"old"`) || strings.Contains(text, `"name":`) ||
		!strings.Contains(text, "data") || strings.Contains(text, callStart) || strings.Count(text, "</tool_result>") != 1 {
		t.Fatalf("bad unmatched result: %s", raw)
	}
}

func TestInvalidToolRequests(t *testing.T) {
	for _, input := range []string{
		`{"messages":[],"tools":[{"type":"custom","name":"other"}]}`,
		`{"messages":[],"tools":[{"type":"function","function":{"name":"x","parameters":{"$ref":"file:///invalid.json"}}}]}`,
		`{"messages":[],"tool_choice":"required"}`,
	} {
		if _, err := newChatTransformer().TransformRequest(t.Context(), []byte(input)); err == nil {
			t.Errorf("accepted %s", input)
		}
	}
}
