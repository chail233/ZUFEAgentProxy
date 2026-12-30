package main

import "context"

type Transformer interface {
	TransformRequest(ctx context.Context, body []byte) ([]byte, error)
	TransformResponse(ctx context.Context, body []byte) ([]byte, error)
}

type ChatTransformer struct{}

func newChatTransformer() Transformer {
	return &ChatTransformer{}
}

func (t *ChatTransformer) TransformRequest(ctx context.Context, body []byte) ([]byte, error) {
	// 后续在这里将工具定义、历史调用和工具结果转换为上游消息。
	return body, nil
}

func (t *ChatTransformer) TransformResponse(ctx context.Context, body []byte) ([]byte, error) {
	// 后续在这里将模型输出的工具调用文本转换为 tool_calls。
	return body, nil
}
