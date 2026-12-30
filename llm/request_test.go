package llm

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mars/marspi-core/logx"
)

type recordingHTTPClient struct {
	response string
	calls    int
}

func (c *recordingHTTPClient) Do(req *http.Request) (*http.Response, error) {
	c.calls++
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(c.response)),
		Request:    req,
	}, nil
}

type scriptedHTTPResponse struct {
	status int
	body   string
}

type scriptedHTTPClient struct {
	responses []scriptedHTTPResponse
	calls     int
}

func (c *scriptedHTTPClient) Do(req *http.Request) (*http.Response, error) {
	index := c.calls
	c.calls++
	if index >= len(c.responses) {
		return nil, fmt.Errorf("unexpected HTTP call %d", c.calls)
	}
	response := c.responses[index]
	return &http.Response{
		StatusCode: response.status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(response.body)),
		Request:    req,
	}, nil
}

type recordingLogger struct {
	lines []string
}

func (l *recordingLogger) Debugf(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func TestRequestContextWithClientUsesInjectedDependencies(t *testing.T) {
	client := &recordingHTTPClient{response: `{"answer":"ok"}`}
	logger := &recordingLogger{}

	got, err := RequestContextWithClient(
		context.Background(), client, logger,
		"http://injected.invalid/chat", map[string]any{"prompt": "hello"}, nil,
		time.Second, 0,
	)
	if err != nil {
		t.Fatal(err)
	}
	if got["answer"] != "ok" || client.calls != 1 {
		t.Fatalf("response=%v calls=%d", got, client.calls)
	}
	if len(logger.lines) < 2 || !strings.Contains(logger.lines[0], "POST http://injected.invalid/chat") {
		t.Fatalf("logs=%v", logger.lines)
	}
}

func TestStreamChatWithClientUsesInjectedDependencies(t *testing.T) {
	client := &recordingHTTPClient{response: "data: {\"model\":\"test\",\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\ndata: [DONE]\n"}
	logger := &recordingLogger{}
	var content string

	response, err := StreamChatWithClient(
		context.Background(), client, logger,
		"http://injected.invalid/chat", map[string]any{"model": "test"}, nil,
		time.Second, func(chunk StreamChunk) error {
			content += chunk.ContentDelta
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if response.Content != "hello" || content != "hello" || client.calls != 1 {
		t.Fatalf("response=%+v content=%q calls=%d", response, content, client.calls)
	}
	if len(logger.lines) == 0 || !strings.Contains(logger.lines[0], "POST stream http://injected.invalid/chat") {
		t.Fatalf("logs=%v", logger.lines)
	}
}

func TestRequestContextWithClientHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := &recordingHTTPClient{response: `{}`}

	_, err := RequestContextWithClient(ctx, client, logx.LoggerFunc(func(string, ...any) {}), "http://injected.invalid", nil, nil, time.Second, 0)
	if err == nil || !strings.Contains(err.Error(), "canceled") || client.calls != 0 {
		t.Fatalf("err=%v calls=%d", err, client.calls)
	}
}
