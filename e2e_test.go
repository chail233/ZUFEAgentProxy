package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

var (
	e2eLive  = flag.Bool("e2e-live", false, "send virtual tool scenarios to ZUFEAgent using ZUFE_API_KEY")
	e2eModel = flag.String("e2e-model", "gpt-3.5-turbo", "model name sent to the upstream")
	e2eRuns  = flag.Int("e2e-runs", 1, "number of passes through all scenarios")
)

// 记录真实发出的每次上游请求，包括纠错。RoundTrip 在收到响应头后返回。
type measuredTransport struct {
	mu      sync.Mutex
	headers []time.Duration
}

func (m *measuredTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	start := time.Now()
	resp, err := http.DefaultTransport.RoundTrip(r)
	m.mu.Lock()
	m.headers = append(m.headers, time.Since(start))
	m.mu.Unlock()
	return resp, err
}

func (m *measuredTransport) timings() []time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.headers
}

type e2eReport struct {
	cases, passed, withTools, controls   int
	selected, accurate, firstTry, noCall int
	first, full                          []time.Duration
}

type e2eClient struct {
	client   *http.Client
	url, key string
	meter    *measuredTransport
	turns    int
	stop     bool
}

func (c *e2eClient) chat(t *testing.T, messages []any, parallel bool) []byte {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"model": *e2eModel, "stream": false, "max_tokens": 512,
		"messages": messages, "tools": json.RawMessage(virtualTools),
		"tool_choice": "auto", "parallel_tool_calls": parallel,
	})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), "POST", c.url, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.key)
	c.turns++
	resp, err := c.client.Do(req)
	if err != nil {
		t.Fatal("gateway request failed or timed out")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil || len(data) > maxBodyBytes {
		t.Fatal("failed to read response")
	}
	if resp.StatusCode != http.StatusOK {
		c.stop = resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 429
		t.Fatalf("gateway HTTP %d", resp.StatusCode)
	}
	if !json.Valid(data) || gjson.GetBytes(data, "choices.#").Int() != 1 {
		t.Fatal("invalid completion envelope")
	}
	return data
}

func (c *e2eClient) run(t *testing.T, tc toolScenario, report *e2eReport) {
	report.cases++
	if len(tc.want) > 0 {
		report.withTools++
	} else {
		report.controls++
	}
	messages := []any{
		map[string]string{"role": "system", "content": "遇到查询请调用提供的工具，不要猜测。收到结果后只按返回顺序原样回复全部 code 值，多个值以空格分隔。"},
		map[string]string{"role": "user", "content": tc.prompt},
	}
	parallel := len(tc.want) > 1
	before, turns := len(c.meter.timings()), c.turns
	start := time.Now()
	defer func() {
		attempts := len(c.meter.timings()) - before
		retries := max(0, attempts-(c.turns-turns))
		t.Logf("total=%s upstream=%d retries=%d", time.Since(start).Round(time.Microsecond), attempts, retries)
		if !*e2eLive {
			expected := 0
			if tc.name == "stock" {
				expected = 1
			}
			if retries != expected {
				t.Errorf("mock retries=%d, want %d", retries, expected)
			}
		}
		if !t.Failed() {
			report.passed++
		}
	}()
	reply := c.chat(t, messages, parallel)
	elapsed := time.Since(start)
	report.first = append(report.first, elapsed)
	attempts := len(c.meter.timings()) - before
	t.Logf("first turn=%s attempts=%d", elapsed.Round(time.Microsecond), attempts)
	if len(tc.want) == 0 {
		if !finalText(reply, "PONG") {
			t.Fatal("expected PONG and no tool call")
		}
		report.noCall++
		return
	}
	calls, namesOK, argsOK := scoreCalls(reply, tc.want)
	if !namesOK {
		t.Fatal("wrong tool selection or invalid call structure")
	}
	report.selected++
	if !argsOK {
		t.Fatal("tool arguments differ from the expected values")
	}
	report.accurate++
	if attempts == 1 {
		report.firstTry++
	}
	// 只有通过评分的虚拟调用才会收到随机回执，不执行任何外部工具。
	messages = append(messages, json.RawMessage(gjson.GetBytes(reply, "choices.0.message").Raw))
	var codes []string
	for _, call := range calls {
		code := "OK-" + rand.Text()[:6]
		codes = append(codes, code)
		messages = append(messages, map[string]string{
			"role": "tool", "tool_call_id": call.ID, "content": `{"code":"` + code + `"}`,
		})
	}
	if !finalText(c.chat(t, messages, parallel), codes...) {
		t.Fatal("tool result not reproduced exactly or model requested another tool")
	}
	report.full = append(report.full, time.Since(start))
}

func latency(data []time.Duration) string {
	if len(data) == 0 {
		return "n/a"
	}
	return fmt.Sprintf("n=%d P50=%s P95=%s", len(data), percentile(data, 50).Round(time.Microsecond), percentile(data, 95).Round(time.Microsecond))
}

func ratio(n, d int) string {
	if d == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%d/%d (%.1f%%)", n, d, 100*float64(n)/float64(d))
}

func TestToolCallingE2E(t *testing.T) {
	if *e2eRuns < 1 {
		t.Fatal("-e2e-runs must be positive")
	}
	base, key, mode := upstreamBaseURL, "mock-key", "mock"
	if *e2eLive {
		mode = "live"
		key = strings.TrimSpace(os.Getenv("ZUFE_API_KEY"))
		if key == "" {
			t.Fatal("live mode requires ZUFE_API_KEY")
		}
	} else {
		mock := httptest.NewServer(mockModel(t))
		defer mock.Close()
		base = mock.URL + "/api"
	}
	upstream, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	meter := &measuredTransport{}
	server := httptest.NewServer(newGatewayWithTransport(upstream, newChatTransformer, meter))
	defer server.Close()
	client := server.Client()
	client.Timeout = 90 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	t.Logf("mode=%s model=%s runs=%d", mode, *e2eModel, *e2eRuns)
	var report e2eReport
	runner := e2eClient{client: client, url: server.URL + "/v1/chat/completions", key: key, meter: meter}
	defer func() {
		times := meter.timings()
		t.Logf("tool selection=%s exact arguments=%s first attempt exact=%s", ratio(report.selected, report.withTools), ratio(report.accurate, report.withTools), ratio(report.firstTry, report.withTools))
		t.Logf("no-tool control=%s end-to-end=%s upstream attempts=%d retries=%d", ratio(report.noCall, report.controls), ratio(report.passed, report.cases), len(times), max(0, len(times)-runner.turns))
		t.Logf("upstream to headers: %s | first turn incl. retries: %s | completed tool round trips: %s", latency(times), latency(report.first), latency(report.full))
	}()
	for run := 1; run <= *e2eRuns; run++ {
		for _, tc := range scenarios {
			t.Run(fmt.Sprintf("%d/%s", run, tc.name), func(t *testing.T) { runner.run(t, tc, &report) })
			if runner.stop {
				t.Fatal("stopping after authentication or rate-limit error")
			}
		}
	}
}

func finalText(reply []byte, codes ...string) bool {
	choice := gjson.GetBytes(reply, "choices.0")
	if choice.Get("finish_reason").Str != "stop" || choice.Get("message.role").Str != "assistant" || choice.Get("message.tool_calls.#").Int() != 0 {
		return false
	}
	words := strings.Fields(choice.Get("message.content").Str)
	if len(words) != len(codes) {
		return false
	}
	for i, code := range codes {
		if words[i] != code {
			return false
		}
	}
	return true
}
