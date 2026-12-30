package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func testGateway(t *testing.T, upstream http.HandlerFunc, transforms Transformers) http.Handler {
	t.Helper()
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	base, err := url.Parse(server.URL + "/api")
	if err != nil {
		t.Fatal(err)
	}
	return newGateway(base, transforms)
}

func TestForwardChat(t *testing.T) {
	const body = `{ "messages": [], "tools": [], "vendor_option": 1234567890123456789 }`
	const reply = `{"error":{"message":"busy"}}`
	gateway := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.RequestURI != "/api/v1/chat/completions?trace=1" {
			t.Errorf("unexpected request: %s %s", r.Method, r.RequestURI)
		}
		if auth := r.Header.Values("Authorization"); len(auth) != 1 || auth[0] != "Bearer client-key" {
			t.Error("client credentials were not preserved")
		}
		if data, err := io.ReadAll(r.Body); err != nil || string(data) != body {
			t.Errorf("unexpected body %q: %v", data, err)
		}
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(429)
		io.WriteString(w, reply)
	}, Transformers{})
	req := httptest.NewRequest("POST", "/v1/chat/completions?trace=1", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer client-key")
	w := httptest.NewRecorder()
	gateway.ServeHTTP(w, req)
	if w.Code != 429 || w.Header().Get("Retry-After") != "5" || w.Body.String() != reply {
		t.Fatalf("upstream response lost: %d %s", w.Code, w.Body)
	}
}

func TestForwardWithoutAuthorization(t *testing.T) {
	gateway := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values("Authorization")) != 0 {
			t.Error("gateway injected credentials")
		}
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, "upstream rejected request")
	}, Transformers{})
	w := httptest.NewRecorder()
	gateway.ServeHTTP(w, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"messages":[]}`)))
	if w.Code != 401 || w.Body.String() != "upstream rejected request" {
		t.Fatalf("expected upstream rejection, got %d %s", w.Code, w.Body)
	}
}

func TestUnsupportedRoutesStayLocal(t *testing.T) {
	gateway := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL.Path)
	}, Transformers{})
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/v1/models", http.StatusNotFound},
		{"POST", "/v1/responses", http.StatusNotFound},
		{"POST", "/v1/embeddings", http.StatusNotFound},
		{"GET", "/v1/chat/completions", http.StatusMethodNotAllowed},
	} {
		w := httptest.NewRecorder()
		gateway.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.want {
			t.Errorf("%s %s: got %d, want %d", tc.method, tc.path, w.Code, tc.want)
		}
	}
}

func TestTransformFields(t *testing.T) {
	const body = `{"messages":[{"role":"user","content":"hello"}],"tools":[],"extra":true}`
	const want = `{"messages":[{"role":"user","content":"你好"}],"tools":[{"type":"function"}],"extra":true}`
	transforms := Transformers{
		Tools: func(_ context.Context, raw []byte) ([]byte, error) {
			if string(raw) != "[]" {
				t.Fatalf("tools: %s", raw)
			}
			return []byte(`[{"type":"function"}]`), nil
		},
		Messages: func(_ context.Context, raw []byte) ([]byte, error) {
			return []byte(strings.Replace(string(raw), "hello", "你好", 1)), nil
		},
	}
	gateway := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil || string(data) != want || r.ContentLength != int64(len(want)) {
			t.Errorf("transformed body %q, length %d, err %v", data, r.ContentLength, err)
		}
		w.WriteHeader(204)
	}, transforms)
	w := httptest.NewRecorder()
	gateway.ServeHTTP(w, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)))
	if w.Code != 204 {
		t.Fatalf("got %d: %s", w.Code, w.Body)
	}
}

func TestFailedTransformStopsForwarding(t *testing.T) {
	gateway := testGateway(t, func(http.ResponseWriter, *http.Request) {
		t.Error("forwarded a rejected request")
	}, Transformers{Tools: func(context.Context, []byte) ([]byte, error) {
		return nil, errors.New("private details")
	}})
	for _, body := range []string{`{"tools":[]}`, `{"tools":`} {
		w := httptest.NewRecorder()
		gateway.ServeHTTP(w, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)))
		if w.Code != 400 || strings.Contains(w.Body.String(), "private details") {
			t.Errorf("unexpected error: %d %s", w.Code, w.Body)
		}
	}
}

func TestStreamBeforeUpstreamFinishes(t *testing.T) {
	release := make(chan struct{})
	gateway := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
			io.WriteString(w, "data: [DONE]\n\n")
		case <-r.Context().Done():
		}
	}, Transformers{})
	server := httptest.NewServer(gateway)
	defer server.Close()
	client := &http.Client{Timeout: 5 * time.Second}
	res, err := client.Post(server.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"stream":true,"messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	reader := bufio.NewReader(res.Body)
	first, err := reader.ReadString('\n')
	close(release)
	if err != nil || first != "data: first\n" {
		t.Fatalf("first event %q: %v", first, err)
	}
	rest, err := io.ReadAll(reader)
	if err != nil || string(rest) != "\ndata: [DONE]\n\n" {
		t.Fatalf("stream end %q: %v", rest, err)
	}
}
