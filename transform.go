package main

import (
	"context"
	"encoding/json"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

type Transformer interface {
	TransformRequest(ctx context.Context, body []byte) ([]byte, error)
	TransformResponse(ctx context.Context, body []byte) ([]byte, error)
}

type ChatTransformer struct {
	tools    map[string]*jsonschema.Schema
	required bool
	single   bool
}

func newChatTransformer() Transformer {
	return &ChatTransformer{}
}

// 上游模型使用的文本协议。ID 只在回放历史时提供。
type textCall struct {
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// 下游 Chat Completions 协议中的 arguments 是 JSON 字符串。
type toolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

const (
	callStart = "<tool_call>"
	callEnd   = "</tool_call>"
)
