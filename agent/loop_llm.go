package agent

import (
	"context"
	"strings"

	"github.com/mars/marspi-core/llm"
)

func (runner *Runner) callLLM(ctx context.Context, model llm.Model, messages []llm.Message, tools []map[string]any, iteration int) (llm.Response, error) {
	runner.emit(Event{Type: EventMessageStart, Iteration: iteration})
	var reasoning, content strings.Builder
	var onChunk llm.StreamHandler
	if runner.Stream {
		onChunk = func(chunk llm.StreamChunk) error {
			if chunk.Done {
				return nil
			}
			if chunk.ReasoningDelta != "" {
				reasoning.WriteString(chunk.ReasoningDelta)
				runner.emit(Event{Type: EventMessageDelta, Iteration: iteration, DeltaField: DeltaReasoning, Delta: reasoning.String()})
			}
			if chunk.ContentDelta != "" {
				content.WriteString(chunk.ContentDelta)
				runner.emit(Event{Type: EventMessageDelta, Iteration: iteration, DeltaField: DeltaContent, Delta: content.String()})
			}
			return nil
		}
	}
	response, err := llm.Call(ctx, model, llm.GenerateRequest{
		Messages: messages, Tools: tools, Options: runner.requestOptions(),
	}, onChunk)
	if err != nil {
		return response, err
	}
	streamed := (reasoning.Len() > 0 || content.Len() > 0) &&
		reasoning.String() == response.ReasoningContent && content.String() == response.Content
	runner.emit(Event{
		Type:         EventMessageEnd,
		Iteration:    iteration,
		Content:      response.Content,
		Reasoning:    response.ReasoningContent,
		FinishReason: response.FinishReason,
		HasToolCalls: response.HasToolCalls,
		Streamed:     streamed,
	})
	return response, nil
}
