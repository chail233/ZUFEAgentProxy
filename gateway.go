package main

import (
	"encoding/json"
	"net/http"
	"net/http/httputil"
	"net/url"
)

func newGateway(base *url.URL, transforms Transformers) http.Handler {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(base)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			writeError(w, http.StatusBadGateway, "upstream_error", "Unable to reach upstream")
		},
	}

	// 上游基址以 /api 结尾，保留客户端的 /v1 路径。
	mux := http.NewServeMux()
	mux.Handle("POST /v1/chat/completions", transforms.wrap(proxy))
	return mux
}

func writeError(w http.ResponseWriter, status int, kind, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{"type": kind, "message": message},
	})
}
