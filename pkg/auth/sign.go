// Package auth implements UU Remote REST API authentication.
package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/wsyzxjn/uulink/pkg/settings"
)

// Sign computes X-Param-SIGN for a UU Remote API request.
//
// Algorithm: HMAC-SHA256(key, material) where
//
//	material = METHOD + PATH(?query) + sorted(x-param-k=v joined by &) + body
func Sign(method string, rawURL string, headers map[string]string, body string) string {
	return SignWithKey(defaultSigningKey, method, rawURL, headers, body)
}

// SignWithKey uses the configured protocol key with the same canonical request
// representation as Sign. It does not replace account authentication.
func SignWithKey(key, method, rawURL string, headers map[string]string, body string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		u = &url.URL{Path: rawURL}
	}

	var b strings.Builder
	b.WriteString(strings.ToUpper(method))
	b.WriteString(u.Path)
	if u.RawQuery != "" {
		b.WriteByte('?')
		b.WriteString(u.RawQuery)
	}

	// Collect x-param-* headers (excluding x-param-sign), lowercase keys, sort
	var params []struct{ k, v string }
	for k, v := range headers {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-param-") && lk != "x-param-sign" {
			params = append(params, struct{ k, v string }{lk, v})
		}
	}
	sort.Slice(params, func(i, j int) bool { return params[i].k < params[j].k })

	for i, p := range params {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(p.k)
		b.WriteByte('=')
		b.WriteString(p.v)
	}

	if body != "" {
		b.WriteString(body)
	}

	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(b.String()))
	return hex.EncodeToString(mac.Sum(nil))
}

// UserAgent returns the compatibility identity for a platform.
func UserAgent(goos string, cfgPlatform int) string {
	return (&Config{Platform: cfgPlatform}).identityFor(goos).UserAgent()
}

// BuildHeaders resolves one consistent client identity for all REST headers.
func BuildHeaders(cfg *Config, ts string) map[string]string {
	if cfg == nil {
		cfg = &Config{}
	}
	identity := cfg.Identity()
	headers := map[string]string{
		"User-Agent": identity.UserAgent(), "X-Param-PLAT": strconv.Itoa(identity.Platform),
		"X-Param-VN": identity.VersionName, "X-Param-VC": identity.VersionCode,
		"X-Param-PKGN": identity.PackageName, "X-Param-CHN": identity.Channel,
		"X-Param-LANG": identity.Language, "X-Param-CNT": identity.Country,
		"X-Param-REL": identity.Release, "X-Param-OPR": identity.Operator,
		"X-Param-TS": ts, "X-Param-client-id": cfg.ClientID,
		"X-Param-device-id": cfg.DeviceID, "X-Param-user-id": cfg.UserID,
	}
	if cfg.JWT != "" {
		headers["Authorization"] = fmt.Sprintf("Bearer %s", cfg.JWT)
	}
	if cfg.GuestID != "" {
		headers["X-Param-guest-id"] = cfg.GuestID
	}
	return headers
}

// APIConfig configures the optional HTTP control API for standalone web consoles.
// Disabled by default; when enabled, Bearer token authentication is always enforced.
type APIConfig struct {
	Enabled bool   `json:"enabled,omitempty"`
	Listen  string `json:"listen,omitempty"`
	Token   string `json:"token,omitempty"`
}

// Config holds credentials and identifiers for UU Remote API auth.
type Config struct {
	APIBaseURL      string           `json:"api_base_url,omitempty"`
	API             APIConfig        `json:"api,omitzero"`
	ClientProfile   ClientProfile    `json:"client_profile,omitzero"`
	Devices         DeviceProfiles   `json:"devices,omitzero"`
	Network         settings.Network `json:"network,omitzero"`
	JWT             string           `json:"jwt"`
	ClientID        string           `json:"client_id"` // IOPlatformUUID
	DeviceID        string           `json:"device_id"` // this device id
	UserID          string           `json:"user_id"`
	Hostname        string           `json:"hostname,omitempty"`
	GuestID         string           `json:"guest_id,omitempty"`
	Platform        int              `json:"platform,omitempty"`
	Mappings        []PortMapping    `json:"mappings,omitempty"`
	AllowLAN        bool             `json:"allow_lan,omitempty"`
	AllowedPorts    []int            `json:"allowed_ports,omitzero"`
	SessionMode     string           `json:"session_mode,omitempty"`
	Sessions        int              `json:"sessions,omitempty"`
	VersionName     string           `json:"version_name,omitempty"`
	VersionCode     string           `json:"version_code,omitempty"`
	StreamerVersion string           `json:"streamer_version,omitempty"`
	// Custom-code assistance: a fixed verification code plus the share this
	// config connects to or serves, so a client can start without flags.
	CustomCode string `json:"custom_code,omitempty"`
	ShareID    string `json:"share_id,omitempty"`
	ShareCode  string `json:"share_code,omitempty"`
	// Identity of the accountless device registered by the unbound guest
	// server, reused across restarts so the assistance ID stays stable.
	UnboundClientID string `json:"unbound_client_id,omitempty"`
	UnboundDeviceID string `json:"unbound_device_id,omitempty"`
	UnboundPlatform int    `json:"unbound_platform,omitempty"`

	// extra keeps the keys this version does not know about, so rewriting
	// the file after a login does not silently drop a user's own entries
	// or fields added by a newer release.
	extra map[string]json.RawMessage
}

// configAlias has the same fields as Config without its methods, so the
// custom (un)marshalers can delegate to the default encoding.
type configAlias Config

// UnmarshalJSON decodes the known fields and retains every other key.
func (c *Config) UnmarshalJSON(data []byte) error {
	var known configAlias
	if err := json.Unmarshal(data, &known); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*c = Config(known)
	for _, key := range knownConfigKeys() {
		delete(raw, key)
	}
	if len(raw) > 0 {
		c.extra = raw
	}
	return nil
}

// MarshalJSON encodes the known fields followed by the retained extra keys.
func (c Config) MarshalJSON() ([]byte, error) {
	data, err := json.Marshal(configAlias(c))
	if err != nil {
		return nil, err
	}
	if len(c.extra) == 0 {
		return data, nil
	}
	var merged map[string]json.RawMessage
	if err := json.Unmarshal(data, &merged); err != nil {
		return nil, err
	}
	for key, value := range c.extra {
		if _, known := merged[key]; !known {
			merged[key] = value
		}
	}
	return json.Marshal(merged)
}

// knownConfigKeys lists the JSON keys that Config decodes itself.
func knownConfigKeys() []string {
	data, _ := json.Marshal(configAlias{})
	var probe map[string]json.RawMessage
	_ = json.Unmarshal(data, &probe)
	keys := make([]string, 0, len(probe)+16)
	for key := range probe {
		keys = append(keys, key)
	}
	// omitempty fields are absent from the probe; list them explicitly.
	return append(keys,
		"hostname", "guest_id", "platform", "mappings", "allow_lan", "allowed_ports",
		"session_mode", "sessions", "version_name", "version_code", "streamer_version",
		"custom_code", "share_id", "share_code", "unbound_client_id", "unbound_device_id",
		"api_base_url", "api", "client_profile", "devices", "network", "unbound_platform",
	)
}

// PortMapping declares one UULink listener and its peer-side target.
// Supports both single ports (int) and ranges (string, e.g. "9000-9010").
type PortMapping struct {
	Protocol    string `json:"protocol,omitempty"`
	SessionSlot int    `json:"session_slot,omitempty"`
	RuleID      string `json:"rule_id,omitempty"`
	LocalHost   string `json:"local_host,omitempty"`
	LocalPort   int    `json:"local_port,omitempty"`
	LocalRange  string `json:"local_range,omitempty"`
	RemoteHost  string `json:"remote_host,omitempty"`
	RemotePort  int    `json:"remote_port,omitempty"`
	RemoteRange string `json:"remote_range,omitempty"`
	Range       string `json:"range,omitempty"`
}

// MarshalJSON writes a range back in the form it was read: a string
// local_port/remote_port, so a rewritten config still looks like the user's.
func (m PortMapping) MarshalJSON() ([]byte, error) {
	out := map[string]any{}
	if m.Protocol != "" {
		out["protocol"] = m.Protocol
	}
	if m.SessionSlot != 0 {
		out["session_slot"] = m.SessionSlot
	}
	if m.RuleID != "" {
		out["rule_id"] = m.RuleID
	}
	if m.LocalHost != "" {
		out["local_host"] = m.LocalHost
	}
	if m.RemoteHost != "" {
		out["remote_host"] = m.RemoteHost
	}
	switch {
	case m.LocalRange != "":
		out["local_port"] = m.LocalRange
	case m.LocalPort != 0:
		out["local_port"] = m.LocalPort
	}
	switch {
	case m.RemoteRange != "":
		out["remote_port"] = m.RemoteRange
	case m.RemotePort != 0:
		out["remote_port"] = m.RemotePort
	}
	if m.Range != "" {
		out["range"] = m.Range
	}
	return json.Marshal(out)
}

// UnmarshalJSON supports local_port and remote_port as either int or string range.
func (m *PortMapping) UnmarshalJSON(data []byte) error {
	var raw struct {
		Protocol    string          `json:"protocol"`
		SessionSlot int             `json:"session_slot"`
		RuleID      string          `json:"rule_id"`
		LocalHost   string          `json:"local_host"`
		LocalPort   json.RawMessage `json:"local_port"`
		LocalRange  string          `json:"local_range"`
		RemoteHost  string          `json:"remote_host"`
		RemotePort  json.RawMessage `json:"remote_port"`
		RemoteRange string          `json:"remote_range"`
		Range       string          `json:"range"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*m = PortMapping{
		Protocol: raw.Protocol, SessionSlot: raw.SessionSlot, RuleID: raw.RuleID,
		LocalHost: raw.LocalHost, RemoteHost: raw.RemoteHost,
		LocalRange: raw.LocalRange, RemoteRange: raw.RemoteRange, Range: raw.Range,
	}

	if err := decodePort(raw.LocalPort, &m.LocalPort, &m.LocalRange); err != nil {
		return fmt.Errorf("local_port: %w", err)
	}
	if err := decodePort(raw.RemotePort, &m.RemotePort, &m.RemoteRange); err != nil {
		return fmt.Errorf("remote_port: %w", err)
	}
	return nil
}

func decodePort(raw json.RawMessage, port *int, portRange *string) error {
	if len(raw) == 0 {
		return nil
	}
	if raw[0] == '"' {
		return json.Unmarshal(raw, portRange)
	}
	return json.Unmarshal(raw, port)
}

// LoadConfigFile reads a JSON config file.
func LoadConfigFile(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	return &cfg, nil
}
