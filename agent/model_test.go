package agent

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/mars/marspi-core/agentctx"
	"github.com/mars/marspi-core/llm"
)

type runnerTestLogger struct{}

func (*runnerTestLogger) Debugf(string, ...any) {}

func TestRunnerInjectsRequestDependencies(t *testing.T) {
	client := &http.Client{}
	logger := &runnerTestLogger{}
	calls := 0
	model := llm.ModelFunc(func(_ context.Context, request llm.GenerateRequest, _ llm.StreamHandler) (llm.Response, error) {
		if request.Options.HTTPClient != client || request.Options.Logger != logger {
			t.Fatalf("request options lost injected dependencies: %+v", request.Options)
		}
		calls++
		if calls == 1 {
			return llm.Response{FinishReason: "stop", Content: "summary"}, nil
		}
		return llm.Response{FinishReason: "stop", Content: "ok"}, nil
	})
	runner := Runner{Model: model, HTTPClient: client, Logger: logger, MaxIter: 1}
	mgr := agentctx.NewWithModel(1, model, nil)
	mgr.CompactPrompt = "summarize"
	mgr.AppendSystem("rules")
	if _, err := runner.Run(context.Background(), mgr, "hello"); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("calls=%d, want compaction and main request", calls)
	}
}

func TestInjectedModelToolRoundTripAndStreaming(t *testing.T) {
	calls := 0
	model := llm.ModelFunc(func(ctx context.Context, request llm.GenerateRequest, onChunk llm.StreamHandler) (llm.Response, error) {
		calls++
		if len(request.Tools) != 2 || onChunk == nil {
			t.Fatal("expected registered tools and a stream handler")
		}
		if calls == 1 {
			return llm.Response{
				FinishReason: "tool_calls",
				ToolCalls: []llm.ToolCall{{
					ID: "echo", Name: "echo_tool", Arguments: map[string]any{"msg": "hi"},
				}},
			}, nil
		}
		messages := request.Messages
		if len(messages) != 3 || messages[0]["content"] != "question" || messages[1]["role"] != "assistant" ||
			messages[2]["tool_call_id"] != "echo" || messages[2]["content"] != "hi" {
			t.Fatalf("unexpected history: %v", messages)
		}
		if !reflect.DeepEqual(messages[1]["tool_calls"], []any{toolCall("echo", "echo_tool", `{"msg":"hi"}`)}) {
			t.Fatalf("missing tool request: %v", messages[1])
		}
		for _, chunk := range []llm.StreamChunk{{ReasoningDelta: "think"}, {ContentDelta: "o"}, {ContentDelta: "k"}} {
			if err := onChunk(chunk); err != nil {
				return llm.Response{}, err
			}
		}
		return llm.Response{FinishReason: "stop", Content: "ok", ReasoningContent: "think", Usage: llm.Usage{TotalTokens: 7}}, nil
	})
	runner := Runner{
		Model: model, Provider: llm.NewProvider("unused", "http://unused.invalid", ""),
		Registry: newTestRegistry(t), Events: NewEmitter(), MaxIter: 2, Stream: true,
	}
	var deltas []string
	var end Event
	var usage llm.Usage
	runner.Events.Subscribe(func(event Event) {
		switch event.Type {
		case EventMessageDelta:
			deltas = append(deltas, string(event.DeltaField)+"="+event.Delta)
		case EventMessageEnd:
			end = event
		case EventLLMEnd:
			usage = event.Usage
		}
	})
	history := agentctx.NewWithModel(100_000, model, nil)
	result, err := runner.Run(context.Background(), history, "question")
	if err != nil || result.StopReason != StopModel || result.Content != "ok" || calls != 2 {
		t.Fatalf("result=%+v calls=%d err=%v", result, calls, err)
	}
	if !reflect.DeepEqual(deltas, []string{"reasoning=think", "content=o", "content=ok"}) || !end.Streamed || usage.TotalTokens != 7 {
		t.Fatalf("deltas=%v end=%+v usage=%+v", deltas, end, usage)
	}
	if history.Len() != 4 || history.Messages[3]["content"] != "ok" || history.Messages[3]["reasoning_content"] != "think" {
		t.Fatalf("missing assistant history: %v", history.Messages)
	}
}

func TestInjectedModelAutoCompactAndRun(t *testing.T) {
	calls := 0
	zero := 0
	options := llm.RequestOptions{Timeout: time.Second, MaxRetries: &zero}
	model := llm.ModelFunc(func(ctx context.Context, request llm.GenerateRequest, onChunk llm.StreamHandler) (llm.Response, error) {
		calls++
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > time.Second || request.Options != options {
			t.Fatalf("lost request budget: deadline=%v options=%+v", deadline, request.Options)
		}
		if calls == 1 {
			if onChunk != nil || request.Tools != nil || len(request.Messages) != 3 || request.Messages[2]["content"] != "summarize" {
				t.Fatalf("unexpected compact request: %+v", request)
			}
			return llm.Response{Content: "summary", FinishReason: "stop"}, nil
		}
		if onChunk == nil || len(request.Tools) == 0 || len(request.Messages) != 2 || request.Messages[1]["content"] != "summary" {
			t.Fatalf("unexpected main request: %+v", request)
		}
		return llm.Response{Content: "done", FinishReason: "stop"}, nil
	})
	history := agentctx.NewWithModel(1, model, nil)
	history.CompactPrompt = "summarize"
	history.AppendSystem("rules")
	runner := Runner{Model: model, Registry: newTestRegistry(t), Stream: true, RequestOptions: options}
	result, err := runner.Run(context.Background(), history, "question")
	if err != nil || result.Content != "done" || calls != 2 || history.Len() != 3 || history.Messages[0]["content"] != "rules" {
		t.Fatalf("result=%+v calls=%d history=%v err=%v", result, calls, history.Messages, err)
	}
}

func TestInjectedModelHonorsCancellationAndTimeout(t *testing.T) {
	for _, scenario := range []string{"cancel", "request", "run"} {
		t.Run(scenario, func(t *testing.T) {
			parent, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			model := llm.ModelFunc(func(ctx context.Context, request llm.GenerateRequest, onChunk llm.StreamHandler) (llm.Response, error) {
				if onChunk != nil {
					t.Fatal("blocking request supplied a stream handler")
				}
				if scenario == "cancel" {
					cancel()
				}
				<-ctx.Done()
				return llm.Response{Content: "late response", FinishReason: "stop"}, nil
			})
			history := agentctx.NewWithModel(100_000, model, nil)
			runner := Runner{Model: model}
			expected, reason := context.DeadlineExceeded, StopTimeout
			switch scenario {
			case "cancel":
				expected, reason = context.Canceled, StopCanceled
			case "request":
				runner.RequestOptions.Timeout = 20 * time.Millisecond
			case "run":
				runner.RunTimeout = 20 * time.Millisecond
			}
			result, err := runner.Run(parent, history, "question")
			if !errors.Is(err, expected) || result.StopReason != reason || history.Len() != 1 || parent.Err() == context.DeadlineExceeded {
				t.Fatalf("result=%+v history=%v err=%v", result, history.Messages, err)
			}
		})
	}
}

func TestLegacyProviderMissingKeyStopsBeforeCompaction(t *testing.T) {
	provider := llm.NewProvider("test", "http://unused.invalid", " ")
	history := agentctx.NewWithModel(1, llm.ModelFunc(func(context.Context, llm.GenerateRequest, llm.StreamHandler) (llm.Response, error) {
		t.Fatal("unexpected compaction")
		return llm.Response{}, nil
	}), nil)
	runner := Runner{Provider: provider}
	result, err := runner.Run(context.Background(), history, "question")
	if err != ErrMissingAPIKey || result.Iterations != 0 || result.StopReason != StopError {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}
