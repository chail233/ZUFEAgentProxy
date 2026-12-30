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

	forward := http.StripPrefix("/v1", proxy)
	mux := http.NewServeMux()
	mux.Handle("/v1/", forward)
	mux.Handle("POST /v1/chat/completions", transforms.wrap(forward))
	mux.Handle("POST /v1/responses", Transformers{Tools: transforms.Tools}.wrap(forward))
	return mux
}

func writeError(w http.ResponseWriter, status int, kind, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{"type": kind, "message": message},
	})
}
