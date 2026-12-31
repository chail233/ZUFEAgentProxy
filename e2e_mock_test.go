package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

const virtualTools = `[
  {"type":"function","function":{"name":"lookup_order","description":"根据订单号查询订单状态码","parameters":{"type":"object","properties":{"order_id":{"type":"string"}},"required":["order_id"],"additionalProperties":false}}},
  {"type":"function","function":{"name":"check_stock","description":"按商品 SKU 和仓库编号查询库存状态码","parameters":{"type":"object","properties":{"sku":{"type":"string"},"warehouse":{"type":"integer"}},"required":["sku","warehouse"],"additionalProperties":false}}},
  {"type":"function","function":{"name":"room_status","description":"根据会议室编号查询会议室状态码","parameters":{"type":"object","properties":{"room":{"type":"string"}},"required":["room"],"additionalProperties":false}}}
]`

type toolScenario struct {
	name, prompt string
	want         map[string]string
}

var scenarios = []toolScenario{
	{"order", "查询订单 Z123 的状态码。", map[string]string{"lookup_order": `{"order_id":"Z123"}`}},
	{"stock", "查询 3 号仓库中商品 SKU T42 的库存状态码。", map[string]string{"check_stock": `{"sku":"T42","warehouse":3}`}},
	{"room", "查询会议室 B205 的状态码。", map[string]string{"room_status": `{"room":"B205"}`}},
	{"parallel", "请在同一轮并行查询订单 Z456 和会议室 A101 的状态码。", map[string]string{"lookup_order": `{"order_id":"Z456"}`, "room_status": `{"room":"A101"}`}},
	{"no-tool", "不需要查询信息，请只回复 PONG。", nil},
}

// 模拟上游只看代理送来的文本。工具调用样本独立于评分用的期望值。
func mockModel(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer mock-key" {
			t.Error("unexpected upstream path, method or authorization")
			w.WriteHeader(400)
			return
		}
		raw, err := io.ReadAll(r.Body)
		req := gjson.ParseBytes(raw)
		if err != nil || req.Get("tools").Exists() || req.Get("tool_choice").Exists() || req.Get("parallel_tool_calls").Exists() || req.Get("stream").Bool() {
			t.Error("upstream received unconverted request")
			w.WriteHeader(400)
			return
		}
		messages := req.Get("messages").Array()
		if len(messages) < 2 || messages[0].Get("role").Str != "system" || messages[1].Get("role").Str != "user" {
			t.Error("missing prompt or user message")
			w.WriteHeader(400)
			return
		}
		prompt := messages[0].Get("content").Str
		for _, part := range []string{"lookup_order", "room_status", "check_stock", "<tool_call>"} {
			if !strings.Contains(prompt, part) {
				t.Errorf("missing %s in prompt", part)
			}
		}
		var reply string
		if len(messages) > 2 {
			if messages[2].Get("role").Str != "assistant" || messages[2].Get("tool_calls").Exists() || !strings.Contains(messages[2].Get("content").Str, "<tool_call>") {
				t.Error("assistant call was not replayed as text")
				w.WriteHeader(400)
				return
			}
			for _, m := range messages[3:] {
				content := m.Get("content").Str
				if m.Get("role").Str != "system" {
					t.Error("expected a system message")
					w.WriteHeader(400)
					return
				}
				if strings.Contains(content, "<tool_result>") {
					_, tail, _ := strings.Cut(content, "<tool_result>")
					data, _, _ := strings.Cut(tail, "</tool_result>")
					id := gjson.Get(data, "id").Str
					if id == "" || !strings.Contains(messages[2].Get("content").Str, id) {
						t.Error("unmatched tool result ID")
					}
					reply += gjson.Get(gjson.Get(data, "result").Str, "code").Str + " "
				} else if strings.Contains(content, "warehouse") {
					reply = `<tool_call>{"name":"check_stock","arguments":{"warehouse":3,"sku":"T42"}}</tool_call>`
				}
			}
		} else {
			question := messages[1].Get("content").Str
			switch {
			case strings.Contains(question, "Z123"):
				reply = `<tool_call>{"name":"lookup_order","arguments":{"order_id":"Z123"}}</tool_call>`
			case strings.Contains(question, "T42"):
				// 故意漏掉仓库编号，触发一次纠错。
				reply = `<tool_call>{"name":"check_stock","arguments":{"sku":"T42"}}</tool_call>`
			case strings.Contains(question, "B205"):
				reply = `<tool_call>{"name":"room_status","arguments":"{\"room\":\"B205\"}"}</tool_call>`
			case strings.Contains(question, "Z456"):
				reply = `<tool_call>{"name":"room_status","arguments":{"room":"A101"}}</tool_call>
<tool_call>{"name":"lookup_order","arguments":{"order_id":"Z456"}}</tool_call>`
			case strings.Contains(question, "PONG"):
				reply = "PONG"
			}
		}
		if reply == "" {
			t.Error("unexpected mock conversation")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"id": "mock-response", "choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]string{"role": "assistant", "content": strings.TrimSpace(reply)}}},
		})
	}
}
