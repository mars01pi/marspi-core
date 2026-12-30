package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/mars/marspi-core/logx"
)

// Request 发起带指数退避重试的 POST 请求，对齐 mangopi 的 _request。
func Request(url string, body map[string]any, headers map[string]string, timeout time.Duration, maxRetries int) (map[string]any, error) {
	return RequestContext(context.Background(), url, body, headers, timeout, maxRetries)
}

// RequestContext 与 Request 相同，但支持通过 ctx 取消进行中的 HTTP 请求。
func RequestContext(ctx context.Context, url string, body map[string]any, headers map[string]string, timeout time.Duration, maxRetries int) (map[string]any, error) {
	return RequestContextWithClient(ctx, nil, nil, url, body, headers, timeout, maxRetries)
}

// RequestContextWithClient 使用调用方提供的 HTTP client 和 Logger 发起请求。
// client 或 logger 为空时分别使用标准 HTTP client 和兼容现有行为的默认 logger。
func RequestContextWithClient(ctx context.Context, client HTTPClient, logger logx.Logger, url string, body map[string]any, headers map[string]string, timeout time.Duration, maxRetries int) (map[string]any, error) {
	if headers == nil {
		headers = map[string]string{"Content-Type": "application/json"}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	client = resolveHTTPClient(client)
	logger = resolveLogger(logger)
	logger.Debugf("POST %s (%d bytes)", url, len(payload))
	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		attemptCtx, cancel := withTimeout(ctx, timeout)
		req, err := http.NewRequestWithContext(attemptCtx, "POST", url, bytes.NewReader(payload))
		if err != nil {
			cancel()
			return nil, err
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			lastErr = err
		} else {
			data, rerr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			cancel()
			if rerr != nil {
				lastErr = rerr
			} else if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				var out map[string]any
				if jerr := json.Unmarshal(data, &out); jerr != nil {
					lastErr = jerr
				} else {
					logger.Debugf("HTTP %d (%d bytes)", resp.StatusCode, len(data))
					if msg := apiErrorFromBody(out); msg != "" {
						return nil, fmt.Errorf("api error: %s", msg)
					}
					return out, nil
				}
			} else if resp.StatusCode >= 500 || resp.StatusCode == 429 {
				lastErr = fmt.Errorf("http %d: %s", resp.StatusCode, string(data))
			} else {
				return nil, fmt.Errorf("http %d: %s", resp.StatusCode, string(data))
			}
		}

		if attempt < maxRetries {
			delay := time.Duration(1<<attempt) * time.Second
			logger.Debugf("llm request failed (attempt %d/%d), retrying in %.1fs: %v",
				attempt+1, maxRetries+1, delay.Seconds(), lastErr)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
		}
	}
	if lastErr == nil {
		lastErr = errors.New("request failed")
	}
	return nil, lastErr
}

func resolveHTTPClient(client HTTPClient) HTTPClient {
	if client == nil {
		return http.DefaultClient
	}
	return client
}

func resolveLogger(logger logx.Logger) logx.Logger {
	if logger == nil {
		return logx.Default()
	}
	return logger
}

func withTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, timeout)
}
