package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func testGateway(t *testing.T, upstream http.HandlerFunc, factory func() Transformer) http.Handler {
	t.Helper()
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	base, err := url.Parse(server.URL + "/api")
	if err != nil {
		t.Fatal(err)
	}
	return newGateway(base, factory)
}

func TestForwardChat(t *testing.T) {
	const body = `{ "messages": [], "tools": [], "vendor_option": 1234567890123456789 }`
	const want = `{ "messages": [], "vendor_option": 1234567890123456789 }`
	const reply = `{"error":{"message":"busy"}}`
	gateway := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.RequestURI != "/api/v1/chat/completions?trace=1" {
			t.Errorf("unexpected request: %s %s", r.Method, r.RequestURI)
		}
		if auth := r.Header.Values("Authorization"); len(auth) != 1 || auth[0] != "Bearer client-key" {
			t.Error("client credentials were not preserved")
		}
		if data, err := io.ReadAll(r.Body); err != nil || string(data) != want {
			t.Errorf("unexpected body %q: %v", data, err)
		}
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(429)
		io.WriteString(w, reply)
	}, newChatTransformer)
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
	}, newChatTransformer)
	w := httptest.NewRecorder()
	gateway.ServeHTTP(w, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"messages":[]}`)))
	if w.Code != 401 || w.Body.String() != "upstream rejected request" {
		t.Fatalf("expected upstream rejection, got %d %s", w.Code, w.Body)
	}
}

func TestUnsupportedRoutesStayLocal(t *testing.T) {
	gateway := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL.Path)
	}, newChatTransformer)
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

type testTransformer struct {
	request  func([]byte) ([]byte, error)
	response func([]byte) ([]byte, error)
}

func (t testTransformer) TransformRequest(_ context.Context, body []byte) ([]byte, error) {
	return t.request(body)
}

func (t testTransformer) TransformResponse(_ context.Context, body []byte) ([]byte, error) {
	return t.response(body)
}

func TestTransformRoundTrip(t *testing.T) {
	const input = `{"messages":[],"tools":[{"name":"lookup"}]}`
	const outgoing = `{"messages":[{"role":"system","content":"lookup"}]}`
	const upstream = `{"content":"ok"}`
	const result = `{"content":"translated"}`
	factory := func() Transformer {
		var sawRequest bool
		return testTransformer{
			request: func(body []byte) ([]byte, error) {
				if sawRequest || string(body) != input {
					t.Fatalf("unexpected request or reused transformer: %s", body)
				}
				sawRequest = true
				return []byte(outgoing), nil
			},
			response: func(body []byte) ([]byte, error) {
				if !sawRequest || string(body) != upstream {
					t.Fatalf("missing request state or unexpected response: %s", body)
				}
				return []byte(result), nil
			},
		}
	}
	gateway := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil || string(data) != outgoing || r.ContentLength != int64(len(outgoing)) {
			t.Errorf("transformed body %q, length %d, err %v", data, r.ContentLength, err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", "old")
		w.Header().Set("X-Request-ID", "req-1")
		io.WriteString(w, upstream)
	}, factory)
	for range 2 {
		w := httptest.NewRecorder()
		gateway.ServeHTTP(w, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(input)))
		if w.Code != 200 || w.Body.String() != result || w.Result().ContentLength != int64(len(result)) {
			t.Fatalf("bad response: %d %s %v", w.Code, w.Body, w.Header())
		}
		if w.Header().Get("ETag") != "" || w.Header().Get("X-Request-ID") != "req-1" {
			t.Fatalf("bad response headers: %v", w.Header())
		}
	}
}

func TestFailedTransformStopsForwarding(t *testing.T) {
	gateway := testGateway(t, func(http.ResponseWriter, *http.Request) {
		t.Error("forwarded a rejected request")
	}, func() Transformer {
		return testTransformer{request: func([]byte) ([]byte, error) {
			return nil, errors.New("private details")
		}}
	})
	for _, body := range []string{`{"tools":[]}`, `{"tools":`} {
		w := httptest.NewRecorder()
		gateway.ServeHTTP(w, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)))
		if w.Code != 400 || strings.Contains(w.Body.String(), "private details") {
			t.Errorf("unexpected error: %d %s", w.Code, w.Body)
		}
	}
}

func TestFailedResponseTransform(t *testing.T) {
	gateway := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":"private"}`)
	}, func() Transformer {
		return testTransformer{
			request:  func(body []byte) ([]byte, error) { return body, nil },
			response: func([]byte) ([]byte, error) { return nil, errors.New("private details") },
		}
	})
	w := httptest.NewRecorder()
	gateway.ServeHTTP(w, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{}`)))
	if w.Code != 502 || strings.Contains(w.Body.String(), "private") {
		t.Fatalf("bad response: %d %s", w.Code, w.Body)
	}
}

func TestNonStreamingChat(t *testing.T) {
	const input = `{"stream":false,"stream_options":{"include_usage":true},"messages":[],"extra":1234567890123456789}`
	const want = `{"stream":false,"messages":[],"extra":1234567890123456789}`
	const answer = `{"choices":[{"message":{"content":"ok"}}]}`
	gateway := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil || string(raw) != want || r.ContentLength != int64(len(want)) {
			t.Errorf("expected non-streaming request, got %s (length %d): %v", raw, r.ContentLength, err)
		}
		if r.Header.Get("Accept") != "application/json" {
			t.Errorf("unexpected Accept: %s", r.Header.Get("Accept"))
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		io.WriteString(w, answer)
	}, newChatTransformer)
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(input))
	req.Header.Set("Accept", "text/event-stream")
	w := httptest.NewRecorder()
	gateway.ServeHTTP(w, req)
	if w.Code != 200 || w.Body.String() != answer {
		t.Fatalf("unexpected reply: %d %s", w.Code, w.Body)
	}
}

func TestUnexpectedSSE(t *testing.T) {
	gateway := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		io.WriteString(w, "data: [DONE]\n\n")
	}, newChatTransformer)
	w := httptest.NewRecorder()
	gateway.ServeHTTP(w, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{}`)))
	if w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "data:") {
		t.Fatalf("unexpected SSE forwarded: %d %s", w.Code, w.Body)
	}
}
