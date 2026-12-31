// Package api implements the UU Remote REST API client.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wsyzxjn/uulink/pkg/auth"
	"github.com/wsyzxjn/uulink/pkg/settings"
)

const defaultBaseURL = auth.DefaultAPIBaseURL

// maxAPIResponseBytes bounds the amount of data decoded from one API response.
// API envelopes are small; the limit prevents a faulty or hostile upstream from
// forcing an unbounded allocation in io.ReadAll.
const maxAPIResponseBytes = 4 << 20

// Client wraps HTTP calls to the UU Remote REST API.
type Client struct {
	cfg     *auth.Config
	http    *http.Client
	baseURL string
}

// ClientOptions configures transport details, primarily for tests and custom
// deployments. Zero values select the production API and default HTTP client.
type ClientOptions struct {
	BaseURL    string
	HTTPClient *http.Client
}

// ResponseError represents a non-zero business response code from the UU Remote API.
type ResponseError struct {
	Code     int
	Message  string
	Response map[string]any
}

func (e *ResponseError) Error() string {
	return fmt.Sprintf("code %d: %s", e.Code, e.Message)
}

// Business codes observed from the API. The ones listed here describe a
// request that is wrong as sent (missing login, bad signature, expired token,
// wrong verification code), so repeating it unchanged cannot succeed.
const (
	// CodeInvalidParams is returned for malformed parameters and for
	// user-scoped calls made without a valid login.
	CodeInvalidParams = 1001
	// CodeInvalidSign is returned when X-Param-SIGN does not verify.
	CodeInvalidSign = 1003
	// CodeTooFrequent is returned when API rate limits are triggered.
	CodeTooFrequent = 1004
	// CodeTokenExpired is returned when the JWT is invalid or has expired.
	CodeTokenExpired = 1120
	// CodeDeviceOrCodeMismatch is returned when a share join carries a wrong
	// device ID or verification code. It is also returned, with the message
	// "please retry", while the served side is re-registering its share after
	// a restart, so it is not treated as permanent.
	CodeDeviceOrCodeMismatch = 1131
	// CodeQRCodeExpired is returned once a login QR code can no longer be used.
	CodeQRCodeExpired = 1190
	// CodeControlledDeviceOffline is returned when attempting to join a share
	// whose controlled side is offline or has disconnected from signaling.
	CodeControlledDeviceOffline = 2001
	// CodeControllerVersionTooLow is returned when the share requires a newer
	// controller client version than the one advertised by this process.
	CodeControllerVersionTooLow = 2007
)

// Permanent reports whether the error describes the request itself rather
// than a transient service condition. Callers that retry on failure should
// give up on permanent errors: they need new input or fresh credentials.
//
// A wrong share code (1131) is deliberately not permanent: the same code is
// returned for a few seconds whenever the served side restarts and has not
// re-uploaded its share sign yet, and a genuinely wrong code is reported on
// every retry anyway.
func (e *ResponseError) Permanent() bool {
	switch e.Code {
	case CodeInvalidParams, CodeInvalidSign, CodeTokenExpired, CodeQRCodeExpired, CodeControllerVersionTooLow:
		return true
	}
	return false
}

// NewClient creates an API client with the given auth config.
func NewClient(cfg *auth.Config) *Client {
	return NewClientWithOptions(cfg, ClientOptions{})
}

// NewClientWithOptions creates an API client with injectable transport details.
func NewClientWithOptions(cfg *auth.Config, options ClientOptions) *Client {
	if cfg == nil {
		cfg = &auth.Config{}
	}
	baseURL := strings.TrimRight(options.BaseURL, "/")
	if baseURL == "" {
		baseURL = strings.TrimRight(cfg.APIBaseURL, "/")
	}
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	httpClient := options.HTTPClient
	if httpClient == nil {
		jar, _ := cookiejar.New(nil) // nil options cannot produce an error
		timeout := cfg.Network.APITimeoutSeconds
		if timeout == 0 {
			timeout = settings.Defaults().APITimeoutSeconds
		}
		httpClient = &http.Client{
			Timeout:   time.Duration(timeout) * time.Second,
			Jar:       jar,
			Transport: newResettableTransport(newDefaultTransport()),
		}
	} else if tr, ok := httpClient.Transport.(*http.Transport); ok {
		cloned := *httpClient
		cloned.Transport = newResettableTransport(tr)
		httpClient = &cloned
	}
	return &Client{
		cfg:     cfg,
		http:    httpClient,
		baseURL: baseURL,
	}
}

// resettableTransport wraps an *http.Transport so a client can atomically swap
// in a clean connection pool after a timeout or transport error. Calling
// CloseIdleConnections alone is not enough for HTTP/2: right after
// http.Client.Timeout fires, Go's http2.ClientConn may still hold the canceled
// stream during async cleanup, causing closeIfIdle to skip the dead socket so
// the next retry multiplexes onto the same blackholed TCP connection.
type resettableTransport struct {
	mu        sync.RWMutex
	transport *http.Transport
}

func newResettableTransport(base *http.Transport) *resettableTransport {
	return &resettableTransport{transport: base}
}

func (r *resettableTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.RLock()
	tr := r.transport
	r.mu.RUnlock()
	return tr.RoundTrip(req)
}

func (r *resettableTransport) Reset() {
	r.mu.Lock()
	old := r.transport
	r.transport = old.Clone()
	r.mu.Unlock()
	old.CloseIdleConnections()
}

func (r *resettableTransport) CloseIdleConnections() {
	r.mu.RLock()
	tr := r.transport
	r.mu.RUnlock()
	tr.CloseIdleConnections()
}

func (r *resettableTransport) current() *http.Transport {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.transport
}

const (
	defaultDialTimeout       = 15 * time.Second
	defaultKeepAliveIdle     = 15 * time.Second
	defaultKeepAliveInterval = 5 * time.Second
	defaultKeepAliveCount    = 3
	defaultIdleConnTimeout   = 30 * time.Second
	defaultHTTP2SendPing     = 15 * time.Second
	defaultHTTP2PingTimeout  = 10 * time.Second
	defaultHTTP2WriteTimeout = 10 * time.Second
)

// newDefaultTransport returns an isolated transport with TCP keepalives,
// shorter idle connection lifetime than typical NAT timeouts, and HTTP/2 PING
// health checks so a silently blackholed connection is torn down promptly
// instead of stalling every recovery retry on the same pooled socket.
func newDefaultTransport() *http.Transport {
	var transport *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = base.Clone()
	} else {
		transport = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: time.Second,
		}
	}
	dialer := &net.Dialer{
		Timeout: defaultDialTimeout,
		KeepAliveConfig: net.KeepAliveConfig{
			Enable:   true,
			Idle:     defaultKeepAliveIdle,
			Interval: defaultKeepAliveInterval,
			Count:    defaultKeepAliveCount,
		},
	}
	transport.DialContext = dialer.DialContext
	transport.IdleConnTimeout = defaultIdleConnTimeout
	transport.HTTP2 = &http.HTTP2Config{
		SendPingTimeout:  defaultHTTP2SendPing,
		PingTimeout:      defaultHTTP2PingTimeout,
		WriteByteTimeout: defaultHTTP2WriteTimeout,
	}
	return transport
}

// ResetConnections drops pooled connections on the underlying HTTP client so
// the next request dials a fresh TCP/TLS connection instead of reusing a
// half-open or blackholed socket.
func (c *Client) ResetConnections() {
	if c == nil || c.http == nil {
		return
	}
	if rt, ok := c.http.Transport.(*resettableTransport); ok {
		rt.Reset()
		return
	}
	c.http.CloseIdleConnections()
}

func (c *Client) resetConnectionsAfterError(ctx context.Context) {
	if ctx != nil && ctx.Err() != nil {
		return
	}
	c.ResetConnections()
}

func (c *Client) withConfig(cfg *auth.Config) *Client {
	return NewClientWithOptions(cfg, ClientOptions{BaseURL: c.baseURL, HTTPClient: c.http})
}

// Do sends an authenticated request and returns the parsed JSON response.
func (c *Client) Do(method, path string, body any) (map[string]any, error) {
	return c.DoContext(context.Background(), method, path, body)
}

// DoContext sends an authenticated request using ctx and returns the raw JSON
// response for protocol inspection. Endpoint helpers should expose typed data.
func (c *Client) DoContext(ctx context.Context, method, path string, body any) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var bodyBytes []byte
	var bodyStr string
	if body != nil {
		var err error
		bodyBytes, err = json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal body: %w", err)
		}
		bodyStr = string(bodyBytes)
	}

	fullURL := c.baseURL + path
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	headers := auth.BuildHeaders(c.cfg, ts)
	sign := auth.SignWithKey(c.cfg.Identity().SigningKey, method, fullURL, headers, bodyStr)
	headers["X-Param-SIGN"] = sign

	var bodyReader io.Reader
	if bodyBytes != nil {
		bodyReader = bytes.NewReader(bodyBytes)
	}

	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("new request: %w", err)
	}

	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		c.resetConnectionsAfterError(ctx)
		return nil, fmt.Errorf("http do: %w", err)
	}
	defer resp.Body.Close()

	return decodeJSONResponse(resp, "API request")
}

func decodeJSONResponse(resp *http.Response, operation string) (map[string]any, error) {
	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s: read response: %w", operation, err)
	}
	if len(responseBody) > maxAPIResponseBytes {
		return nil, fmt.Errorf("%s: response body exceeds %d bytes", operation, maxAPIResponseBytes)
	}
	httpOK := resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices

	// The API reports business failures such as 1002 (object not found) and
	// 1120 (token expired) with HTTP 400 and a normal {code,msg,data} envelope.
	// Decode the envelope first so callers can react to the business code.
	var result map[string]any
	if err := json.Unmarshal(responseBody, &result); err != nil {
		if !httpOK {
			return nil, fmt.Errorf("%s: unexpected HTTP status %d", operation, resp.StatusCode)
		}
		return nil, fmt.Errorf("%s: decode JSON response: %w", operation, err)
	}
	if code, ok := result["code"].(float64); ok && code != 0 {
		message, _ := result["msg"].(string)
		return nil, &ResponseError{Code: int(code), Message: message, Response: result}
	}
	if !httpOK {
		return nil, fmt.Errorf("%s: unexpected HTTP status %d", operation, resp.StatusCode)
	}
	return result, nil
}

func responseData(response map[string]any, operation string) (map[string]any, error) {
	data, ok := response["data"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s response has no data", operation)
	}
	return data, nil
}

// UserInfo is the user data returned for the active login.
type UserInfo struct {
	UserID   string
	Nickname string
	Raw      map[string]any
}

// GetUserInfo fetches current user info.
func (c *Client) GetUserInfo() (*UserInfo, error) {
	return c.GetUserInfoContext(context.Background())
}

// GetUserInfoContext fetches current user info using ctx.
func (c *Client) GetUserInfoContext(ctx context.Context) (*UserInfo, error) {
	response, err := c.DoContext(ctx, "GET", "/api/v1/user/info", nil)
	if err != nil {
		return nil, err
	}
	data, err := responseData(response, "user info")
	if err != nil {
		return nil, err
	}
	user := &UserInfo{Raw: data}
	user.UserID, _ = data["user_id"].(string)
	user.Nickname, _ = data["nickname"].(string)
	return user, nil
}

// DeviceInfo is one entry returned by the device-list endpoint.
type DeviceInfo struct {
	DeviceID    string
	Alias       string
	Status      string
	Platform    int
	ClientID    string
	VersionName string
}

// GetDeviceList fetches and normalizes all device-list groups.
func (c *Client) GetDeviceList() ([]DeviceInfo, error) {
	return c.GetDeviceListContext(context.Background())
}

// GetDeviceListContext fetches and normalizes all device-list groups using ctx.
func (c *Client) GetDeviceListContext(ctx context.Context) ([]DeviceInfo, error) {
	response, err := c.DoContext(ctx, "GET", "/api/v1/device/list", nil)
	if err != nil {
		return nil, err
	}
	data, err := responseData(response, "device list")
	if err != nil {
		return nil, err
	}

	var devices []DeviceInfo
	for _, group := range []string{"current_device", "my_binded_devices", "others_shared_devices"} {
		var items []any
		switch value := data[group].(type) {
		case []any:
			items = value
		case map[string]any:
			items = []any{value}
		}
		for _, item := range items {
			raw, ok := item.(map[string]any)
			if !ok {
				continue
			}
			device := DeviceInfo{}
			device.DeviceID, _ = raw["device_id"].(string)
			device.Alias, _ = raw["alias"].(string)
			device.Status, _ = raw["status"].(string)
			if platform, ok := raw["platform"].(float64); ok {
				device.Platform = int(platform)
			}
			device.ClientID, _ = raw["client_id"].(string)
			device.VersionName, _ = raw["version_name"].(string)
			devices = append(devices, device)
		}
	}
	return devices, nil
}

// JoinRoom joins a room by device ID.
func (c *Client) JoinRoom(deviceID string, forceJoin bool) (map[string]any, error) {
	return c.JoinRoomContext(context.Background(), deviceID, forceJoin)
}

// JoinRoomContext joins a room by device ID using ctx.
func (c *Client) JoinRoomContext(ctx context.Context, deviceID string, forceJoin bool) (map[string]any, error) {
	return c.DoContext(ctx, "POST", "/api/v1/room/join/by_device/"+deviceID, map[string]bool{"force_join": forceJoin})
}

// RoomJoinResponse holds parsed room join data.
type RoomJoinResponse struct {
	RoomID    string         `json:"room_id"`
	NRDAuth   string         `json:"nrd_auth"`   // X-Param-Auth token for signaling
	ReconnKey string         `json:"reconn_key"` // X-Param-Reconn-Key for reconnection
	Gateways  []string       `json:"gateways"`   // signaling gateway URLs
	RawData   map[string]any `json:"-"`          // full response data for debugging
}

// ParseRoomJoin extracts room connection info from a join response.
// The response format is explored at runtime; this tries multiple field name variants.
func ParseRoomJoin(resp map[string]any) (*RoomJoinResponse, error) {
	data, ok := resp["data"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("no data field in response: %v", resp)
	}

	rj := &RoomJoinResponse{RawData: data}

	// Try common field names for room ID
	for _, key := range []string{"room_id", "roomId", "id"} {
		if v, ok := data[key].(string); ok && v != "" {
			rj.RoomID = v
			break
		}
	}

	// NRD auth token — may be nested
	for _, key := range []string{"nrd_auth", "auth", "token", "nrd_token", "auth_token"} {
		if v, ok := data[key].(string); ok && v != "" {
			rj.NRDAuth = v
			break
		}
	}

	// Reconnection key
	for _, key := range []string{"reconn_key", "reconnKey", "reconnect_key"} {
		if v, ok := data[key].(string); ok && v != "" {
			rj.ReconnKey = v
			break
		}
	}

	// Gateways list
	for _, key := range []string{"gateways", "gateway_list", "sig_urls", "signaling_urls"} {
		if gws, ok := data[key].([]any); ok {
			for _, g := range gws {
				if s, ok := g.(string); ok {
					rj.Gateways = append(rj.Gateways, s)
				}
				if m, ok := g.(map[string]any); ok {
					if s, ok := m["url"].(string); ok {
						rj.Gateways = append(rj.Gateways, s)
					}
				}
			}
			if len(rj.Gateways) > 0 {
				break
			}
		}
	}

	return rj, nil
}
