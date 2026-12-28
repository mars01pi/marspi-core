package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
)

type GenerateRequest struct {
	Messages []Message
	Tools    []map[string]any
	Options  RequestOptions
}

type Model interface {
	Generate(ctx context.Context, request GenerateRequest, onChunk StreamHandler) (Response, error)
}

type ModelFunc func(context.Context, GenerateRequest, StreamHandler) (Response, error)

func (generate ModelFunc) Generate(ctx context.Context, request GenerateRequest, onChunk StreamHandler) (Response, error) {
	if generate == nil {
		return Response{}, errors.New("model function is nil")
	}
	return generate(ctx, request, onChunk)
}

func Call(ctx context.Context, model Model, request GenerateRequest, onChunk StreamHandler) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	if model == nil {
		return Response{}, errors.New("model is not configured")
	}
	timeout, _ := request.Options.Limits()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if onChunk != nil {
		deliver := onChunk
		onChunk = func(chunk StreamChunk) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := deliver(chunk); err != nil {
				return err
			}
			return ctx.Err()
		}
	}
	response, err := model.Generate(ctx, request, onChunk)
	if cause := ctx.Err(); cause != nil {
		return response, cause
	}
	if err != nil {
		return response, err
	}
	if response.HasToolCalls && len(response.ToolCalls) == 0 {
		return response, errors.New("model indicated tool calls but returned none")
	}
	response.HasToolCalls = len(response.ToolCalls) != 0
	response.RawMessage, err = response.assistantMessage()
	return response, err
}

func (response Response) assistantMessage() (Message, error) {
	message := maps.Clone(response.RawMessage)
	if message == nil {
		message = Message{"role": "assistant", "content": response.Content}
		if response.ReasoningContent != "" {
			message["reasoning_content"] = response.ReasoningContent
		}
	}
	if len(response.ToolCalls) == 0 || message["tool_calls"] != nil || message["function_call"] != nil {
		return message, nil
	}
	calls := make([]any, 0, len(response.ToolCalls))
	for _, call := range response.ToolCalls {
		arguments := call.Arguments
		if arguments == nil {
			arguments = map[string]any{}
		}
		encoded, err := json.Marshal(arguments)
		if err != nil {
			return nil, fmt.Errorf("encode arguments for %s: %w", call.Name, err)
		}
		kind := call.Type
		if kind == "" {
			kind = "function"
		}
		calls = append(calls, map[string]any{
			"id": call.ID, "type": kind,
			"function": map[string]any{"name": call.Name, "arguments": string(encoded)},
		})
	}
	message["tool_calls"] = calls
	return message, nil
}
