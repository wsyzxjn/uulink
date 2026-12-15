package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wsyzxjn/uulink/pkg/auth"
)

func TestDoContextRejectsOversizedResponse(t *testing.T) {
	client := NewClientWithOptions(&auth.Config{}, ClientOptions{
		BaseURL: "https://api.example",
		HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			body := `{"code":0,"data":{"padding":"` + strings.Repeat("x", maxAPIResponseBytes) + `"}}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(body)),
				Header:     make(http.Header),
			}, nil
		})},
	})

	_, err := client.DoContext(context.Background(), http.MethodGet, "/oversized", nil)
	if err == nil || !strings.Contains(err.Error(), "response body exceeds") {
		t.Fatalf("DoContext() error = %v, want oversized response error", err)
	}
}

func TestJoinRoomByShareCodeContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := NewClientWithOptions(&auth.Config{}, ClientOptions{
		BaseURL: "https://api.example",
		HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			<-req.Context().Done()
			return nil, req.Context().Err()
		})},
	})

	_, err := client.JoinRoomByShareCodeContext(ctx, "connect", "code")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("JoinRoomByShareCodeContext() error = %v, want context.Canceled", err)
	}
}

type trackingTransport struct {
	roundTrip  func(*http.Request) (*http.Response, error)
	closeCount atomic.Int32
}

func (t *trackingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.roundTrip(req)
}

func (t *trackingTransport) CloseIdleConnections() {
	t.closeCount.Add(1)
}

func TestNewClientUsesIsolatedHardenedTransport(t *testing.T) {
	client := NewClient(&auth.Config{})
	rt, ok := client.http.Transport.(*resettableTransport)
	if !ok || rt == nil {
		t.Fatalf("NewClient() Transport = %T, want *resettableTransport", client.http.Transport)
	}
	transport := rt.current()
	if transport == nil {
		t.Fatal("resettableTransport underlying *http.Transport is nil")
	}
	if transport == http.DefaultTransport {
		t.Fatal("NewClient() reused http.DefaultTransport instead of an isolated transport")
	}
	if transport.IdleConnTimeout <= 0 || transport.IdleConnTimeout > 30*time.Second {
		t.Fatalf("IdleConnTimeout = %v, want (0, 30s]", transport.IdleConnTimeout)
	}
	if transport.HTTP2 == nil {
		t.Fatal("HTTP2 config is nil, want PING health check settings")
	}
	if transport.HTTP2.SendPingTimeout <= 0 || transport.HTTP2.PingTimeout <= 0 || transport.HTTP2.WriteByteTimeout <= 0 {
		t.Fatalf("HTTP2 config = %+v, want positive SendPingTimeout, PingTimeout, and WriteByteTimeout", transport.HTTP2)
	}
}

func TestDoContextClosesIdleConnectionsOnTransportError(t *testing.T) {
	transport := &trackingTransport{
		roundTrip: func(req *http.Request) (*http.Response, error) {
			if err := req.Context().Err(); err != nil {
				return nil, err
			}
			return nil, context.DeadlineExceeded
		},
	}
	client := NewClientWithOptions(&auth.Config{}, ClientOptions{
		BaseURL:    "https://api.example",
		HTTPClient: &http.Client{Transport: transport},
	})

	if _, err := client.DoContext(context.Background(), http.MethodPost, "/api/v2/room/join/share/by_code", map[string]string{}); err == nil {
		t.Fatal("DoContext() error = nil, want transport timeout error")
	}
	if got := transport.closeCount.Load(); got != 1 {
		t.Fatalf("CloseIdleConnections() called %d times, want 1", got)
	}

	// Caller-initiated cancellation should not tear down healthy pooled connections.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.DoContext(ctx, http.MethodGet, "/test", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("DoContext(canceled) error = %v, want context.Canceled", err)
	}
	if got := transport.closeCount.Load(); got != 1 {
		t.Fatalf("CloseIdleConnections() called %d times after caller cancel, want 1", got)
	}
}
