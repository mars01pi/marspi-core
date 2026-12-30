package llm

import (
	"context"
	"errors"
	"strings"
)

var ErrMissingAPIKey = errors.New("model API key is not configured")

type providerModel struct {
	provider Provider
}

func FromProvider(provider Provider) Model {
	if provider == nil {
		return nil
	}
	return providerModel{provider: provider}
}

func (model providerModel) ValidateModel() error {
	if strings.TrimSpace(model.provider.APIKey()) == "" {
		return ErrMissingAPIKey
	}
	return nil
}

func (model providerModel) Generate(ctx context.Context, request GenerateRequest, onChunk StreamHandler) (Response, error) {
	if err := model.ValidateModel(); err != nil {
		return Response{}, err
	}
	provider := model.provider
	timeout, retries := request.Options.Limits()
	client := request.Options.HTTPClient
	logger := request.Options.Logger
	body := provider.BuildBody(request.Messages, request.Tools)
	if onChunk != nil {
		var handlerErr error
		response, err := StreamChatWithClient(ctx, client, logger, provider.APIURL(), body, provider.Headers(), timeout, func(chunk StreamChunk) error {
			handlerErr = onChunk(chunk)
			return handlerErr
		})
		if err == nil {
			if response.Model == "" {
				response.Model = provider.Model()
			}
			return response, nil
		}
		if handlerErr != nil || retries == 0 || ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return response, err
		}
		resolveLogger(logger).Debugf("stream failed, fallback blocking: %v", err)
		retries--
	}
	raw, err := RequestContextWithClient(ctx, client, logger, provider.APIURL(), body, provider.Headers(), timeout, retries)
	if err != nil {
		return Response{}, err
	}
	response := provider.ParseResponse(raw)
	if response.Model == "" {
		response.Model = provider.Model()
	}
	return response, nil
}
