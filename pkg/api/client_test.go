//go:build integration

package api

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wsyzxjn/uulink/pkg/auth"
)

func TestNewClientUsesCookieJar(t *testing.T) {
	client := NewClient(&auth.Config{})
	if client.http.Jar == nil {
		t.Fatal("NewClient() HTTP client has no cookie jar")
	}
}

func TestDoContextReturnsResponseError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":403,"msg":"denied","data":{}}`))
	}))
	defer server.Close()

	client := NewClientWithOptions(&auth.Config{}, ClientOptions{
		BaseURL:    server.URL,
		HTTPClient: server.Client(),
	})
	_, err := client.DoContext(context.Background(), http.MethodGet, "/test", nil)
	var responseErr *ResponseError
	if !errors.As(err, &responseErr) {
		t.Fatalf("DoContext() error = %v, want ResponseError", err)
	}
	if responseErr.Code != 403 || responseErr.Message != "denied" {
		t.Fatalf("ResponseError = %+v", responseErr)
	}
}

func TestDoContextReturnsResponseErrorForHTTP400Envelope(t *testing.T) {
	// The production API answers business failures such as an expired token
	// with HTTP 400 and a normal {code,msg} envelope.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":1120,"msg":"token expired","data":{}}`))
	}))
	defer server.Close()

	client := NewClientWithOptions(&auth.Config{}, ClientOptions{
		BaseURL:    server.URL,
		HTTPClient: server.Client(),
	})
	_, err := client.DoContext(context.Background(), http.MethodGet, "/test", nil)
	var responseErr *ResponseError
	if !errors.As(err, &responseErr) {
		t.Fatalf("DoContext() error = %v, want ResponseError", err)
	}
	if responseErr.Code != 1120 || responseErr.Message != "token expired" {
		t.Fatalf("ResponseError = %+v", responseErr)
	}
}

func TestDoContextReportsHTTPStatusWithoutEnvelope(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream unavailable", http.StatusBadGateway)
	}))
	defer server.Close()

	client := NewClientWithOptions(&auth.Config{}, ClientOptions{
		BaseURL:    server.URL,
		HTTPClient: server.Client(),
	})
	_, err := client.DoContext(context.Background(), http.MethodGet, "/test", nil)
	if err == nil || !strings.Contains(err.Error(), "unexpected HTTP status 502") {
		t.Fatalf("DoContext() error = %v, want HTTP status error", err)
	}
}

func TestDoContextCancellation(t *testing.T) {
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		<-request.Context().Done()
		return nil, request.Context().Err()
	})
	client := NewClientWithOptions(&auth.Config{}, ClientOptions{
		BaseURL:    "https://example.invalid",
		HTTPClient: &http.Client{Transport: transport},
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := client.DoContext(ctx, http.MethodGet, "/test", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("DoContext() error = %v, want context.Canceled", err)
	}
}

func TestReportRequestUsesConfiguredHTTPClient(t *testing.T) {
	t.Setenv("UULINK_STREAMER_VERSION", "")
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.String() != "https://relay.example/api/v1/ip" {
			t.Fatalf("report URL = %q", request.URL.String())
		}
		if request.Header.Get("x-param-sv") != "V7.0.0" {
			t.Fatalf("report ignored streamer version: %v", request.Header)
		}
		if request.Header.Get("x-report-token") != "report-token" {
			t.Fatalf("report token header = %q", request.Header.Get("x-report-token"))
		}
		signed := map[string]string{"x-param-nonce": request.Header.Get("x-param-nonce"), "x-param-sv": "V7.0.0"}
		if want := auth.SignWithKey(auth.RelayReportSigningKey, http.MethodGet, request.URL.String(), signed, ""); request.Header.Get("x-param-sign") != want {
			t.Fatal("report is not signed with the relay report key")
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"code":0,"data":{}}`)),
			Header:     make(http.Header),
		}, nil
	})
	client := NewClientWithOptions(&auth.Config{StreamerVersion: "V7.0.0"}, ClientOptions{
		BaseURL:    "https://api.example",
		HTTPClient: &http.Client{Transport: transport},
	})

	room := &RoomConnectionInfo{ReportURL: "https://relay.example", ReportToken: "report-token"}
	if _, err := client.ReportIP(room); err != nil {
		t.Fatalf("ReportIP(): %v", err)
	}
}

func TestTypedUserAndDeviceResponses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/user/info":
			_, _ = w.Write([]byte(`{"code":0,"data":{"user_id":"u1","nickname":"tester"}}`))
		case "/api/v1/device/list":
			_, _ = w.Write([]byte(`{"code":0,"data":{"current_device":{"device_id":"d1","alias":"Mac","status":"online","platform":4,"client_id":"c1","version_name":"4.38.0"},"my_binded_devices":[],"others_shared_devices":[]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewClientWithOptions(&auth.Config{}, ClientOptions{
		BaseURL:    server.URL,
		HTTPClient: server.Client(),
	})
	user, err := client.GetUserInfo()
	if err != nil {
		t.Fatalf("GetUserInfo(): %v", err)
	}
	if user.UserID != "u1" || user.Nickname != "tester" {
		t.Fatalf("user = %+v", user)
	}
	devices, err := client.GetDeviceList()
	if err != nil {
		t.Fatalf("GetDeviceList(): %v", err)
	}
	if len(devices) != 1 || devices[0].DeviceID != "d1" || devices[0].Platform != 4 {
		t.Fatalf("devices = %+v", devices)
	}
}

type blackholeProxy struct {
	listener net.Listener
	target   string

	mu        sync.Mutex
	conns     []*proxiedConn
	done      chan struct{}
	closeOnce sync.Once
	accepted  atomic.Int32
}

type proxiedConn struct {
	client     net.Conn
	server     net.Conn
	blackholed atomic.Bool
}

func startBlackholeProxy(t *testing.T, targetAddr string) *blackholeProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen proxy: %v", err)
	}
	p := &blackholeProxy{
		listener: ln,
		target:   targetAddr,
		done:     make(chan struct{}),
	}
	go p.acceptLoop()
	t.Cleanup(p.Close)
	return p
}

func (p *blackholeProxy) Addr() string {
	return p.listener.Addr().String()
}

func (p *blackholeProxy) acceptLoop() {
	for {
		clientConn, err := p.listener.Accept()
		if err != nil {
			return
		}
		serverConn, err := net.Dial("tcp", p.target)
		if err != nil {
			_ = clientConn.Close()
			continue
		}
		p.accepted.Add(1)
		pc := &proxiedConn{client: clientConn, server: serverConn}
		p.mu.Lock()
		p.conns = append(p.conns, pc)
		p.mu.Unlock()
		go p.bridge(pc)
	}
}

func (p *blackholeProxy) bridge(pc *proxiedConn) {
	defer func() {
		_ = pc.server.Close()
		_ = pc.client.Close()
	}()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		buf := make([]byte, 32*1024)
		for {
			n, err := pc.client.Read(buf)
			if n > 0 && !pc.blackholed.Load() {
				if _, werr := pc.server.Write(buf[:n]); werr != nil && !pc.blackholed.Load() {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		buf := make([]byte, 32*1024)
		for {
			n, err := pc.server.Read(buf)
			if n > 0 && !pc.blackholed.Load() {
				if _, werr := pc.client.Write(buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				if pc.blackholed.Load() {
					// Keep the client side open without FIN/RST to emulate a
					// silently blackholed TCP flow until test cleanup.
					<-p.done
				}
				return
			}
		}
	}()
	wg.Wait()
}

func (p *blackholeProxy) BlackholeExisting() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, pc := range p.conns {
		pc.blackholed.Store(true)
		_ = pc.server.Close()
	}
}

func (p *blackholeProxy) Close() {
	p.closeOnce.Do(func() {
		close(p.done)
		_ = p.listener.Close()
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, pc := range p.conns {
			_ = pc.server.Close()
			_ = pc.client.Close()
		}
	})
}

func newProxiedHTTP2TestServer(t *testing.T) (*httptest.Server, *blackholeProxy, *atomic.Int32) {
	t.Helper()
	var protoMajor atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		protoMajor.Store(int32(r.ProtoMajor))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"ok":true}}`))
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)

	proxy := startBlackholeProxy(t, server.Listener.Addr().String())
	return server, proxy, &protoMajor
}

func TestDoContextRecoversFromBlackholedHTTP2Connection(t *testing.T) {
	server, proxy, protoMajor := newProxiedHTTP2TestServer(t)

	transport := server.Client().Transport.(*http.Transport).Clone()
	transport.ForceAttemptHTTP2 = true
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, proxy.Addr())
	}

	client := NewClientWithOptions(&auth.Config{}, ClientOptions{
		BaseURL: server.URL,
		HTTPClient: &http.Client{
			Timeout:   250 * time.Millisecond,
			Transport: transport,
		},
	})

	if _, err := client.DoContext(context.Background(), http.MethodPost, "/api/v2/room/join/share/by_code", map[string]string{}); err != nil {
		t.Fatalf("initial DoContext() failed: %v", err)
	}
	if got := protoMajor.Load(); got != 2 {
		t.Fatalf("negotiated HTTP/%d, want HTTP/2", got)
	}

	// Blackhole the established HTTP/2 connection without closing it.
	proxy.BlackholeExisting()

	if _, err := client.DoContext(context.Background(), http.MethodPost, "/api/v2/room/join/share/by_code", map[string]string{}); err == nil {
		t.Fatal("DoContext() on blackholed connection succeeded, want timeout")
	}

	// The timeout must have evicted the blackholed connection so the next
	// retry dials a fresh TCP connection and succeeds immediately.
	if _, err := client.DoContext(context.Background(), http.MethodPost, "/api/v2/room/join/share/by_code", map[string]string{}); err != nil {
		t.Fatalf("retry DoContext() after blackhole failed: %v", err)
	}
	if got := proxy.accepted.Load(); got < 2 {
		t.Fatalf("proxy accepted %d connections, want >= 2 after recovery", got)
	}
}

func TestHTTP2HealthCheckClosesBlackholedConnectionBeforeClientTimeout(t *testing.T) {
	server, proxy, protoMajor := newProxiedHTTP2TestServer(t)

	transport := server.Client().Transport.(*http.Transport).Clone()
	transport.ForceAttemptHTTP2 = true
	transport.HTTP2 = &http.HTTP2Config{
		SendPingTimeout:  120 * time.Millisecond,
		PingTimeout:      120 * time.Millisecond,
		WriteByteTimeout: 200 * time.Millisecond,
	}
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, proxy.Addr())
	}

	client := NewClientWithOptions(&auth.Config{}, ClientOptions{
		BaseURL: server.URL,
		HTTPClient: &http.Client{
			Timeout:   10 * time.Second,
			Transport: transport,
		},
	})

	if _, err := client.DoContext(context.Background(), http.MethodPost, "/api/v2/room/join/share/by_code", map[string]string{}); err != nil {
		t.Fatalf("initial DoContext() failed: %v", err)
	}
	if got := protoMajor.Load(); got != 2 {
		t.Fatalf("negotiated HTTP/%d, want HTTP/2", got)
	}

	proxy.BlackholeExisting()

	start := time.Now()
	if _, err := client.DoContext(context.Background(), http.MethodPost, "/api/v2/room/join/share/by_code", map[string]string{}); err == nil {
		t.Fatal("DoContext() on blackholed connection succeeded, want error")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("blackholed HTTP/2 request took %v, want PING health check to fail well before 10s Client.Timeout", elapsed)
	}

	if _, err := client.DoContext(context.Background(), http.MethodPost, "/api/v2/room/join/share/by_code", map[string]string{}); err != nil {
		t.Fatalf("retry DoContext() after PING teardown failed: %v", err)
	}
}
