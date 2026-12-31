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
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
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
		contentText := message.Get("content").Str
		text, calls, err := t.parseCalls(contentText)
		if err != nil {
			return nil, &toolCallError{reason: err.Error(), previous: contentText}
		}
		if len(calls) == 0 {
			if t.required {
				return nil, &toolCallError{reason: "本轮要求调用指定范围内的工具，但回答中没有工具调用。", previous: contentText}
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

func openFence(text string) (string, bool) {
	if !strings.HasPrefix(text, "```") {
		return text, false
	}
	line, rest, ok := strings.Cut(text, "\n")
	if ok {
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "```", "```json", "```xml", "```text", "```html":
			return rest, true
		}
	}
	return text, false
}

func (t *ChatTransformer) parseCalls(content string) (string, []toolCall, error) {
	input := strings.TrimSpace(content)
	if inner, fenced := openFence(input); fenced {
		block, closed := strings.CutSuffix(inner, "\n```")
		if !closed || !strings.HasPrefix(strings.TrimSpace(block), callStart) || strings.Contains(block, "```") {
			return content, nil, nil
		}
		input = strings.TrimSpace(block)
	}
	prefix, rest, found := strings.Cut(input, callStart)
	if !found || (strings.TrimSpace(prefix) != "" && !strings.HasSuffix(strings.TrimRight(prefix, " \t"), "\n")) || strings.Contains(prefix, "```") {
		return content, nil, nil
	}
	var calls []toolCall
	for {
		var call textCall
		payload, fenced := openFence(strings.TrimSpace(rest))
		decoder := json.NewDecoder(strings.NewReader(payload))
		if err := decoder.Decode(&call); err != nil {
			return "", nil, errors.New("工具调用必须是包含 name 和 arguments 的完整 JSON 对象。")
		}
		// 按 JSON 边界找结束标签，参数字符串本身也可能包含 </tool_call>。
		tail := strings.TrimSpace(payload[decoder.InputOffset():])
		if fenced {
			var closed bool
			tail, closed = strings.CutPrefix(tail, "```")
			if !closed {
				return "", nil, errors.New("工具调用的代码块不完整。")
			}
		}
		tail, ok := strings.CutPrefix(strings.TrimSpace(tail), callEnd)
		if !ok {
			return "", nil, errors.New("每个工具调用都需要完整的 </tool_call> 结束标签。")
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
			return "", nil, errors.New("本轮只能输出一个工具调用。")
		}
	}
	return strings.TrimSpace(prefix), calls, nil
}

func (t *ChatTransformer) validateCall(call textCall) (toolCall, error) {
	schema, ok := t.tools[call.Name]
	if !ok {
		return toolCall{}, errors.New("工具名无效，请使用本轮可用工具列表中的准确名称。")
	}
	if len(call.Arguments) > 0 && call.Arguments[0] == '"' {
		var decoded string
		if err := json.Unmarshal(call.Arguments, &decoded); err != nil {
			return toolCall{}, errors.New("arguments 字符串无法解码。")
		}
		call.Arguments = json.RawMessage(decoded)
	}
	if !isJSONObject(call.Arguments) {
		return toolCall{}, errors.New("arguments 必须是合法的 JSON 对象。")
	}
	args, err := jsonschema.UnmarshalJSON(bytes.NewReader(call.Arguments))
	if err != nil {
		return toolCall{}, errors.New("arguments 无法解析为 JSON。")
	}
	if err := schema.Validate(args); err != nil {
		return toolCall{}, parameterError(err)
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

// 只把受限的字段名和类型写入纠错提示，不包含模型返回的参数值。
func parameterError(err error) error {
	if problem, ok := errors.AsType[*jsonschema.ValidationError](err); ok {
		for len(problem.Causes) > 0 {
			problem = problem.Causes[0]
		}
		switch issue := problem.ErrorKind.(type) {
		case *kind.Required:
			if len(issue.Missing) > 0 && functionName.MatchString(issue.Missing[0]) {
				return errors.New("缺少必填参数 " + issue.Missing[0] + "。")
			}
		case *kind.Type:
			path := strings.Join(problem.InstanceLocation, ".")
			if functionName.MatchString(path) {
				return errors.New("参数 " + path + " 的类型应为 " + strings.Join(issue.Want, " 或 ") + "。")
			}
		}
	}
	return errors.New("参数不符合工具的 JSON Schema，请检查必填字段、类型和取值范围。")
}
