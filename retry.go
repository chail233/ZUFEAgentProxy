package main

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/tidwall/sjson"
)

const maxToolRetries = 2

type toolCallError struct {
	reason   string
	previous string
}

func (e *toolCallError) Error() string { return e.reason }

type retryTransport struct {
	base        http.RoundTripper
	transformer Transformer
	original    []byte
	stream      streamOptions
}

func (t *retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	attempt := req
	for retries := 0; ; retries++ {
		if err := ctx.Err(); err != nil {
			attempt.Body.Close()
			return nil, err
		}
		resp, err := t.base.RoundTrip(attempt)
		if err != nil {
			return nil, err
		}
		err = prepareResponse(ctx, resp, t.transformer, t.stream)
		if err == nil {
			return resp, nil
		}
		resp.Body.Close()

		invalid, ok := errors.AsType[*toolCallError](err)
		if !ok || retries >= maxToolRetries {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		// 每次从已转换的原始请求开始，避免重复注入工具定义或累积错误回复。
		body, err := invalid.correction(t.original)
		if err != nil {
			return nil, err
		}
		attempt = req.Clone(ctx)
		attempt.Body = io.NopCloser(bytes.NewReader(body))
		attempt.ContentLength = int64(len(body))
		attempt.GetBody = nil
	}
}

func (e *toolCallError) correction(body []byte) ([]byte, error) {
	// 不把过长的模型输出带入下一轮。
	if strings.TrimSpace(e.previous) != "" && len(e.previous) <= 16<<10 {
		var err error
		body, err = sjson.SetBytes(body, "messages.-1", map[string]string{"role": "assistant", "content": e.previous})
		if err != nil {
			return nil, err
		}
	}
	hint := "上一次工具调用未通过校验，工具尚未执行。" + e.reason +
		" 请根据原始请求和工具定义重新生成完整调用，只输出 <tool_call>{\"name\":\"工具名\",\"arguments\":{}}</tool_call> 格式的标签。arguments 必须是符合定义的 JSON 对象，不要加 Markdown。"
	return sjson.SetBytes(body, "messages.-1", map[string]string{"role": "system", "content": hint})
}
