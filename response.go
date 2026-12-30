package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func (t *ChatTransformer) TransformResponse(ctx context.Context, body []byte) ([]byte, error) {
	if len(t.tools) == 0 {
		return body, nil
	}

	for i, choice := range gjson.GetBytes(body, "choices").Array() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// 被截断或过滤的回答不能触发工具。
		if reason := choice.Get("finish_reason").Str; reason != "" && reason != "stop" {
			continue
		}
		message := choice.Get("message")
		if message.Get("refusal").Str != "" {
			continue
		}
		text, calls, err := t.parseCalls(message.Get("content").Str)
		if err != nil {
			return nil, err
		}
		if len(calls) == 0 {
			if t.required {
				return nil, errors.New("model omitted required tool call")
			}
			continue
		}
		prefix := "choices." + strconv.Itoa(i) + "."
		var content any
		if text != "" {
			content = text
		}
		body, err = sjson.SetBytes(body, prefix+"message.content", content)
		if err != nil {
			return nil, err
		}
		body, err = sjson.SetBytes(body, prefix+"message.tool_calls", calls)
		if err != nil {
			return nil, err
		}
		body, err = sjson.SetBytes(body, prefix+"finish_reason", "tool_calls")
		if err != nil {
			return nil, err
		}
	}
	return body, nil
}

// 只识别回答末尾独立成行的调用，避免把正文、代码示例当成指令。
func (t *ChatTransformer) parseCalls(content string) (string, []toolCall, error) {
	prefix, rest, found := strings.Cut(strings.TrimSpace(content), callStart)
	if !found || (strings.TrimSpace(prefix) != "" && !strings.HasSuffix(strings.TrimRight(prefix, " \t"), "\n")) || strings.Contains(prefix, "```") {
		return content, nil, nil
	}
	var calls []toolCall
	for {
		var call textCall
		decoder := json.NewDecoder(strings.NewReader(rest))
		if err := decoder.Decode(&call); err != nil {
			return "", nil, err
		}
		// 按 JSON 边界找结束标签，参数字符串本身也可能包含 </tool_call>。
		tail, ok := strings.CutPrefix(strings.TrimSpace(rest[decoder.InputOffset():]), callEnd)
		if !ok {
			return "", nil, errors.New("incomplete tool call")
		}
		converted, err := t.validateCall(call)
		if err != nil {
			return "", nil, err
		}
		calls = append(calls, converted)
		tail = strings.TrimSpace(tail)
		if tail == "" {
			break
		}
		rest, ok = strings.CutPrefix(tail, callStart)
		if !ok {
			return content, nil, nil
		}
		if t.single {
			return "", nil, errors.New("parallel calls disabled")
		}
	}
	return strings.TrimSpace(prefix), calls, nil
}

func (t *ChatTransformer) validateCall(call textCall) (toolCall, error) {
	schema, ok := t.tools[call.Name]
	if !ok || !isJSONObject(call.Arguments) {
		return toolCall{}, errors.New("unknown tool or invalid arguments")
	}
	args, err := jsonschema.UnmarshalJSON(bytes.NewReader(call.Arguments))
	if err != nil {
		return toolCall{}, err
	}
	if err := schema.Validate(args); err != nil {
		return toolCall{}, err
	}
	// 重新序列化已校验的对象，确保下游解析的值与校验结果一致。
	raw, err := json.Marshal(args)
	if err != nil {
		return toolCall{}, err
	}
	result := toolCall{ID: "call_" + rand.Text(), Type: "function"}
	result.Function.Name = call.Name
	result.Function.Arguments = string(raw)
	return result, nil
}
