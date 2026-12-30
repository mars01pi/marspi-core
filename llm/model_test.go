package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestProviderModelUsesRequestDependenciesForStreamFallback(t *testing.T) {
	client := &scriptedHTTPClient{responses: []scriptedHTTPResponse{
		{status: http.StatusServiceUnavailable, body: "temporary"},
		{status: http.StatusOK, body: `{"choices":[{"finish_reason":"stop","message":{"content":"retried"}}]}`},
	}}
	logger := &recordingLogger{}
	model := FromProvider(NewProvider("test", "http://injected.invalid/chat", "test-key"))
	retries := 1
	response, err := Call(context.Background(), model, GenerateRequest{
		Options: RequestOptions{MaxRetries: &retries, HTTPClient: client, Logger: logger},
	}, func(StreamChunk) error { return nil })
	if err != nil || response.Content != "retried" || client.calls != 2 {
		t.Fatalf("response=%+v err=%v calls=%d", response, err, client.calls)
	}
	if len(logger.lines) == 0 || !strings.Contains(strings.Join(logger.lines, "\n"), "fallback blocking") {
		t.Fatalf("logs=%v", logger.lines)
	}
}

func TestProviderModelStreamAndHandlerFailure(t *testing.T) {
	fixture := loadSSEFixture(t, "stream_text.sse")
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		attempts.Add(1)
		if request.Header.Get("Authorization") != "Bearer test-key" {
			t.Error("missing provider authorization")
		}
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(writer, fixture)
	}))
	defer server.Close()
	model := FromProvider(NewProvider("test", server.URL, "test-key"))
	var content string
	response, err := Call(context.Background(), model, GenerateRequest{}, func(chunk StreamChunk) error {
		content += chunk.ContentDelta
		return nil
	})
	if err != nil || content != "Hello, world!" || response.Content != content || response.Model != "gpt-4o" || response.Usage.TotalTokens != 15 {
		t.Fatalf("content=%q response=%+v err=%v", content, response, err)
	}
	stop := errors.New("consumer stopped")
	_, err = Call(context.Background(), model, GenerateRequest{}, func(StreamChunk) error { return stop })
	if !errors.Is(err, stop) || attempts.Load() != 2 {
		t.Fatalf("handler failure triggered fallback: attempts=%d err=%v", attempts.Load(), err)
	}
}

func TestCallKeepsProviderFieldsAndOwnsMessage(t *testing.T) {
	raw := Message{"role": "assistant", "content": "ok", "vendor": "extra"}
	model := ModelFunc(func(context.Context, GenerateRequest, StreamHandler) (Response, error) {
		return Response{Content: "ok", FinishReason: "stop", RawMessage: raw}, nil
	})
	response, err := Call(context.Background(), model, GenerateRequest{}, nil)
	if err != nil || response.RawMessage["vendor"] != "extra" {
		t.Fatalf("response=%+v err=%v", response, err)
	}
	response.RawMessage["ts"] = 1
	if _, changed := raw["ts"]; changed {
		t.Fatal("history changed model-owned message")
	}
}

func TestCallRejectsInvalidToolResponses(t *testing.T) {
	for _, invalid := range []Response{
		{HasToolCalls: true},
		{ToolCalls: []ToolCall{{Name: "invalid", Arguments: map[string]any{"value": make(chan int)}}}},
	} {
		model := ModelFunc(func(context.Context, GenerateRequest, StreamHandler) (Response, error) {
			return invalid, nil
		})
		if _, err := Call(context.Background(), model, GenerateRequest{}, nil); err == nil {
			t.Fatalf("accepted invalid tool response: %+v", invalid)
		}
	}
}
