package agentctx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/mars/marspi-core/llm"
)

func TestCompactSummaryText(t *testing.T) {
	if got := compactSummaryText(llm.Response{Content: "hello"}); got != "hello" {
		t.Errorf("content: got %q", got)
	}
	if got := compactSummaryText(llm.Response{ReasoningContent: "<summary>x</summary>"}); got != "<summary>x</summary>" {
		t.Errorf("reasoning fallback: got %q", got)
	}
	if got := compactSummaryText(llm.Response{}); got != "" {
		t.Errorf("empty: got %q", got)
	}
}

func TestFullCompactNoToolsInRequest(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"finish_reason": "stop",
				"message":       map[string]any{"role": "assistant", "content": "<summary>ok</summary>"},
			}},
		})
	}))
	defer srv.Close()

	p := llm.NewProvider("gpt-4", srv.URL, "k")
	m := &Manager{
		Messages: []llm.Message{
			{"role": "system", "content": "sys"},
			{"role": "user", "content": "q"},
		},
		provider: p,
		tools:    []map[string]any{{"type": "function", "function": map[string]any{"name": "read"}}},
		now:      func() int64 { return 1 },
	}
	if err := m.fullCompact(); err != nil {
		t.Fatal(err)
	}
	if _, ok := gotBody["tools"]; ok {
		t.Error("compact request should not include tools")
	}
	if len(m.Messages) != 2 || m.Messages[1]["content"] != "<summary>ok</summary>" {
		t.Fatalf("unexpected messages: %+v", m.Messages)
	}
}

func TestFullCompactReasoningFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"finish_reason": "stop",
				"message": map[string]any{
					"role":              "assistant",
					"content":           "",
					"reasoning_content": "<summary>from reasoning</summary>",
				},
			}},
		})
	}))
	defer srv.Close()

	p := llm.NewProvider("deepseek-chat", srv.URL, "k")
	m := &Manager{
		Messages: []llm.Message{{"role": "user", "content": "q"}},
		provider: p,
		now:      func() int64 { return 1 },
	}
	if err := m.fullCompact(); err != nil {
		t.Fatal(err)
	}
	content, _ := m.Messages[len(m.Messages)-1]["content"].(string)
	if !strings.Contains(content, "from reasoning") {
		t.Fatalf("expected reasoning summary, got %q", content)
	}
}

func TestFullCompactRollbackOnFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"finish_reason": "stop",
				"message":       map[string]any{"role": "assistant", "content": ""},
			}},
		})
	}))
	defer srv.Close()

	p := llm.NewProvider("gpt-4", srv.URL, "k")
	orig := []llm.Message{{"role": "user", "content": "q"}}
	m := &Manager{Messages: append([]llm.Message(nil), orig...), provider: p, now: func() int64 { return 1 }}
	err := m.fullCompact()
	if err == nil || !strings.Contains(err.Error(), "llm respon null") {
		t.Fatalf("expected null error, got %v", err)
	}
	if len(m.Messages) != 1 || m.Messages[0]["content"] != "q" {
		t.Fatalf("prompt should be rolled back, got %+v", m.Messages)
	}
}

func TestCompactRejectsIncompleteResponses(t *testing.T) {
	for _, scenario := range []struct {
		name, finish, content, reasoning string
		withTool                         bool
	}{
		{name: "truncated", finish: "length", content: "partial"},
		{name: "error", finish: "error", content: "upstream error"},
		{name: "missing_finish", content: "unconfirmed"},
		{name: "filtered_reasoning", finish: "content_filter", reasoning: "partial"},
		{name: "tool_calls", finish: "tool_calls", content: "calling", withTool: true},
		{name: "tool_with_stop", finish: "stop", content: "calling", withTool: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			message := llm.Message{"role": "assistant", "content": scenario.content, "reasoning_content": scenario.reasoning}
			if scenario.withTool {
				message["tool_calls"] = []any{map[string]any{
					"id": "call", "type": "function", "function": map[string]any{"name": "read", "arguments": "{}"},
				}}
			}
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				_ = json.NewEncoder(writer).Encode(map[string]any{
					"choices": []any{map[string]any{"finish_reason": scenario.finish, "message": message}},
				})
			}))
			defer server.Close()
			manager := New(1, llm.NewProvider("test", server.URL, "test"), nil, nil)
			manager.AppendSystem("rules")
			manager.AppendUser("original question")
			manager.AppendAssistant(llm.Message{"role": "assistant", "content": "answer"})
			original := make([]llm.Message, manager.Len())
			for index, entry := range manager.Messages {
				original[index] = cloneMsg(entry)
			}
			if err := manager.FullCompact(); err == nil || !reflect.DeepEqual(manager.Messages, original) {
				t.Fatalf("manual compact: err=%v history=%v", err, manager.Messages)
			}
			_, err := manager.PrepareForAPIContext(context.Background(), llm.RequestOptions{})
			if err != nil || manager.continuousFails != 1 || !reflect.DeepEqual(manager.Messages, original) {
				t.Fatalf("auto compact: err=%v failures=%d history=%v", err, manager.continuousFails, manager.Messages)
			}
		})
	}
}
