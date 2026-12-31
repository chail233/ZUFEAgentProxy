package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const maxBodyBytes = 32 << 20

func newGateway(base *url.URL, newTransformer func() Transformer) http.Handler {
	return newGatewayWithTransport(base, newTransformer, http.DefaultTransport)
}

func newGatewayWithTransport(base *url.URL, newTransformer func() Transformer, transport http.RoundTripper) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		transformer := newTransformer()
		body, stream := prepareRequest(w, r, transformer)
		if body == nil {
			return
		}

		proxy := httputil.ReverseProxy{
			Rewrite: func(p *httputil.ProxyRequest) {
				p.SetURL(base)
				p.Out.Header.Set("Accept", "application/json")
				p.Out.Header.Set("Accept-Encoding", "identity")
			},
			Transport: &retryTransport{base: transport, transformer: transformer, original: body, stream: stream},
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				if _, ok := errors.AsType[*toolCallError](err); ok {
					writeError(w, http.StatusBadGateway, "invalid_tool_call", "Model returned an invalid tool call after two retries")
					return
				}
				writeError(w, http.StatusBadGateway, "upstream_error", "Unable to obtain a valid upstream response")
			},
		}
		proxy.ServeHTTP(w, r)
	})
	return mux
}

func prepareRequest(w http.ResponseWriter, r *http.Request, t Transformer) ([]byte, streamOptions) {
	var stream streamOptions
	if enc := r.Header.Get("Content-Encoding"); enc != "" && enc != "identity" {
		writeError(w, 415, "invalid_request_error", "Expected uncompressed JSON")
		return nil, stream
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		writeError(w, 413, "invalid_request_error", "Request body too large")
		return nil, stream
	}
	if err != nil || !isJSONObject(body) {
		writeError(w, 400, "invalid_request_error", "Expected a JSON object")
		return nil, stream
	}
	stream.enabled = gjson.GetBytes(body, "stream").Type == gjson.True
	stream.includeUsage = gjson.GetBytes(body, "stream_options.include_usage").Type == gjson.True
	body, err = t.TransformRequest(r.Context(), body)
	if err != nil || !isJSONObject(body) {
		writeError(w, 400, "invalid_request_error", "Request transformation failed")
		return nil, stream
	}
	body, err = disableStreaming(body)
	if err != nil {
		writeError(w, 400, "invalid_request_error", "Invalid stream parameters")
		return nil, stream
	}

	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.TransferEncoding = nil
	r.Header.Del("Content-Length")
	return body, stream
}

func disableStreaming(body []byte) ([]byte, error) {
	if gjson.GetBytes(body, "stream").Exists() {
		var err error
		body, err = sjson.SetBytes(body, "stream", false)
		if err != nil {
			return nil, err
		}
	}
	return sjson.DeleteBytes(body, "stream_options")
}

func prepareResponse(ctx context.Context, resp *http.Response, t Transformer, stream streamOptions) error {
	// 上游错误原样返回，避免把错误信息当作模型回答。
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mediaType == "text/event-stream" {
		return errors.New("unexpected streaming response")
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return err
	}
	if len(body) > maxBodyBytes || !isJSONObject(body) {
		return errors.New("expected a JSON response within the size limit")
	}
	result, err := t.TransformResponse(ctx, body)
	if err != nil {
		return err
	}
	if !isJSONObject(result) {
		return errors.New("invalid transformed response")
	}
	if stream.enabled {
		result, err = encodeStream(result, stream.includeUsage)
		if err != nil {
			return err
		}
		resp.Header.Set("Content-Type", "text/event-stream; charset=utf-8")
		resp.Header.Set("Cache-Control", "no-cache")
	} else {
		resp.Header.Set("Content-Type", "application/json")
	}

	// 成功时替换并关闭原始流，失败时由 retryTransport 关闭。
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(result))
	resp.ContentLength = int64(len(result))
	resp.Header.Set("Content-Length", strconv.Itoa(len(result)))
	resp.Header.Del("ETag")
	return nil
}

func isJSONObject(body []byte) bool {
	return json.Valid(body) && bytes.TrimSpace(body)[0] == '{'
}

func writeError(w http.ResponseWriter, status int, kind, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{"type": kind, "message": message},
	})
}
