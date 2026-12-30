package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// FieldTransformer 接收一个字段的原始 JSON，返回替换后的 JSON。
// 缺失的字段不会触发回调。回调需要支持多个请求并发调用。
type FieldTransformer func(ctx context.Context, raw []byte) ([]byte, error)

type Transformers struct {
	Tools    FieldTransformer
	Messages FieldTransformer
}

func (t Transformers) wrap(next http.Handler) http.Handler {
	// 未注册转换器时直接转发，包括大请求和压缩请求。
	if t.Tools == nil && t.Messages == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if enc := r.Header.Get("Content-Encoding"); enc != "" && enc != "identity" {
			writeError(w, 415, "invalid_request_error", "Expected uncompressed JSON")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<20))
		if err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				writeError(w, 413, "invalid_request_error", "Request body too large")
			} else {
				writeError(w, 400, "invalid_request_error", "Cannot read request body")
			}
			return
		}
		if !json.Valid(body) || bytes.TrimSpace(body)[0] != '{' {
			writeError(w, 400, "invalid_request_error", "Expected a JSON object")
			return
		}
		body, err = replaceField(r.Context(), body, "tools", t.Tools)
		if err == nil {
			body, err = replaceField(r.Context(), body, "messages", t.Messages)
		}
		if err != nil {
			writeError(w, 400, "invalid_request_error", "Request transformation failed")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		r.TransferEncoding = nil
		r.Header.Del("Content-Length")
		next.ServeHTTP(w, r)
	})
}

func replaceField(ctx context.Context, body []byte, name string, transform FieldTransformer) ([]byte, error) {
	if transform == nil {
		return body, nil
	}
	field := gjson.GetBytes(body, name)
	if !field.Exists() {
		return body, nil
	}
	raw, err := transform(ctx, []byte(field.Raw))
	if err != nil {
		return nil, err
	}
	if !json.Valid(raw) {
		return nil, errors.New("invalid transformed JSON")
	}
	return sjson.SetRawBytes(body, name, raw)
}
