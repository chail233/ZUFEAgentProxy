package main

import (
	"bytes"
	"encoding/json"
	"errors"
)

type streamOptions struct {
	enabled      bool
	includeUsage bool
}

// encodeStream 在全部校验完成后一次性生成 SSE，避免向客户端发送中间重试结果。
func encodeStream(body []byte, includeUsage bool) ([]byte, error) {
	var chunk map[string]any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&chunk); err != nil {
		return nil, err
	}
	choices, _ := chunk["choices"].([]any)
	if len(choices) == 0 {
		return nil, errors.New("missing completion choices")
	}
	for i, value := range choices {
		choice, _ := value.(map[string]any)
		delta, ok := choice["message"].(map[string]any)
		if !ok {
			return nil, errors.New("missing completion message")
		}
		delete(choice, "message")
		choice["delta"] = delta
		if choice["index"] == nil {
			choice["index"] = i
		}
		if delta["role"] == nil {
			delta["role"] = "assistant"
		}
		calls, ok := delta["tool_calls"].([]any)
		if delta["tool_calls"] != nil && !ok {
			return nil, errors.New("invalid completion tool calls")
		}
		for j, value := range calls {
			call, ok := value.(map[string]any)
			if !ok {
				return nil, errors.New("invalid completion tool call")
			}
			call["index"] = j
		}
		if choice["finish_reason"] == nil {
			choice["finish_reason"] = "stop"
			if len(calls) > 0 {
				choice["finish_reason"] = "tool_calls"
			}
		}
	}

	chunk["object"] = "chat.completion.chunk"
	usage := chunk["usage"]
	delete(chunk, "usage")
	if includeUsage {
		chunk["usage"] = nil
	}

	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	writeEvent := func() error {
		buf.WriteString("data: ")
		if err := encoder.Encode(chunk); err != nil {
			return err
		}
		buf.WriteByte('\n') // Encode 已写入第一个换行符。
		return nil
	}
	if err := writeEvent(); err != nil {
		return nil, err
	}
	if includeUsage && usage != nil {
		chunk["choices"] = []any{}
		chunk["usage"] = usage
		if err := writeEvent(); err != nil {
			return nil, err
		}
	}
	buf.WriteString("data: [DONE]\n\n")
	return buf.Bytes(), nil
}
