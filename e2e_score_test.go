package main

import (
	"encoding/json"
	"github.com/tidwall/gjson"
	"reflect"
	"slices"
	"testing"
	"time"
)

// 每种虚拟工具在同一用例中只出现一次，工具顺序、参数键顺序不影响评分。
func scoreCalls(reply []byte, want map[string]string) ([]toolCall, bool, bool) {
	choice := gjson.GetBytes(reply, "choices.0")
	if choice.Get("finish_reason").Str != "tool_calls" || choice.Get("message.role").Str != "assistant" {
		return nil, false, false
	}
	var calls []toolCall
	if json.Unmarshal([]byte(choice.Get("message.tool_calls").Raw), &calls) != nil || len(calls) != len(want) {
		return nil, false, false
	}
	ids, names := map[string]bool{}, map[string]bool{}
	argsOK := true
	for _, call := range calls {
		name := call.Function.Name
		expected, ok := want[name]
		if !ok || call.Type != "function" || call.ID == "" || ids[call.ID] || names[name] {
			return nil, false, false
		}
		ids[call.ID], names[name] = true, true
		var gotArgs, wantArgs map[string]any
		if json.Unmarshal([]byte(call.Function.Arguments), &gotArgs) != nil ||
			json.Unmarshal([]byte(expected), &wantArgs) != nil || !reflect.DeepEqual(gotArgs, wantArgs) {
			argsOK = false
		}
	}
	return calls, true, argsOK
}

func percentile(data []time.Duration, p int) time.Duration {
	sorted := slices.Clone(data)
	slices.Sort(sorted)
	return sorted[(len(sorted)*p+99)/100-1]
}

func TestE2EScore(t *testing.T) {
	want := map[string]string{"lookup_order": `{"order_id":"Z123"}`, "check_stock": `{"sku":"T42","warehouse":3}`}
	order := `{"id":"a","type":"function","function":{"name":"lookup_order","arguments":"{\"order_id\":\"Z123\"}"}}`
	stock := `{"id":"b","type":"function","function":{"name":"check_stock","arguments":"{\"warehouse\":3,\"sku\":\"T42\"}"}}`
	for _, tc := range []struct {
		name, calls     string
		namesOK, argsOK bool
	}{
		{"reordered", stock + "," + order, true, true},
		{"missing", order, false, false},
		{"duplicate", order + "," + order, false, false},
		{"wrong tool", stock + `,{"id":"c","type":"function","function":{"name":"unknown","arguments":"{}"}}`, false, false},
		{"wrong value", stock + `,{"id":"a","type":"function","function":{"name":"lookup_order","arguments":"{\"order_id\":\"Z999\"}"}}`, true, false},
		{"missing ID", stock + `,{"type":"function","function":{"name":"lookup_order","arguments":"{\"order_id\":\"Z123\"}"}}`, false, false},
	} {
		reply := []byte(`{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[` + tc.calls + `]}}]}`)
		_, names, args := scoreCalls(reply, want)
		if names != tc.namesOK || args != tc.argsOK {
			t.Errorf("%s: got %t/%t", tc.name, names, args)
		}
	}
}

func TestE2ELatency(t *testing.T) {
	data := []time.Duration{4, 1, 3, 2, 100}
	if percentile(data, 50) != 3 || percentile(data, 95) != 100 {
		t.Fatal("wrong nearest-rank percentile")
	}
}
