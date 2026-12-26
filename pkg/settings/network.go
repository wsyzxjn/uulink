// Package settings contains shared transport settings, independent of login state.
package settings

import (
	"fmt"
	"net/url"

	"github.com/pion/stun/v3"
)

// Network uses explicit units so JSON values do not depend on Go duration units.
// Zero selects the compatibility default. Empty stun_servers disables STUN;
// an omitted/null list selects automatic discovery from the signaling gateway.
type Network struct {
	STUNServers              []string `json:"stun_servers"`
	APITimeoutSeconds        int      `json:"api_timeout_seconds,omitempty"`
	SignalingTimeoutSeconds  int      `json:"signaling_timeout_seconds,omitempty"`
	ControlAckTimeoutSeconds int      `json:"control_ack_timeout_seconds,omitempty"`
	TransportTimeoutSeconds  int      `json:"transport_timeout_seconds,omitempty"`
	ConnectTimeoutSeconds    int      `json:"connect_timeout_seconds,omitempty"`
	HalfCloseTimeoutSeconds  int      `json:"half_close_timeout_seconds,omitempty"`
	KeepAliveSeconds         int      `json:"keepalive_seconds,omitempty"`
	UDPBufferBytes           int      `json:"udp_buffer_bytes,omitempty"`
	UDPIdleTimeoutSeconds    int      `json:"udp_idle_timeout_seconds,omitempty"`
	PathProbeIntervalSeconds int      `json:"path_probe_interval_seconds,omitempty"`
	EnableQUIC               *bool    `json:"enable_quic,omitempty"`
	BondTCP                  bool     `json:"bond_tcp,omitempty"`
	SCTPReceiveBufferBytes   int      `json:"sctp_receive_buffer_bytes,omitempty"`
	SCTPMinCwndBytes         int      `json:"sctp_min_cwnd_bytes,omitempty"`
	SCTPCwndCAStepBytes      int      `json:"sctp_cwnd_ca_step_bytes,omitempty"`
	SCTPRTOMaxMS             int      `json:"sctp_rto_max_ms,omitempty"`
	SessionLimit             int      `json:"session_limit,omitempty"`
}

const (
	DefaultSessionLimit = 16
	// HardSessionLimit is a resource guard, including untrusted expansion requests.
	HardSessionLimit = 64
)

// Resolve validates and fills a copy; it never mutates the caller's configuration.
func (n Network) Resolve() (Network, error) {
	if n.BondTCP && !n.QUICEnabled(true) {
		return Network{}, fmt.Errorf("network.bond_tcp requires QUIC")
	}
	for _, field := range []struct {
		name              string
		value             *int
		fallback, maximum int
	}{
		{"api_timeout_seconds", &n.APITimeoutSeconds, 60, 3600},
		{"signaling_timeout_seconds", &n.SignalingTimeoutSeconds, 10, 3600},
		{"control_ack_timeout_seconds", &n.ControlAckTimeoutSeconds, 15, 3600},
		{"transport_timeout_seconds", &n.TransportTimeoutSeconds, 30, 3600},
		{"connect_timeout_seconds", &n.ConnectTimeoutSeconds, 10, 3600},
		{"half_close_timeout_seconds", &n.HalfCloseTimeoutSeconds, 60, 86400},
		{"keepalive_seconds", &n.KeepAliveSeconds, 30, 3600},
		{"udp_buffer_bytes", &n.UDPBufferBytes, 4 << 20, 64 << 20},
		{"udp_idle_timeout_seconds", &n.UDPIdleTimeoutSeconds, 60, 86400},
		{"path_probe_interval_seconds", &n.PathProbeIntervalSeconds, 0, 3600},
		{"sctp_receive_buffer_bytes", &n.SCTPReceiveBufferBytes, 4 << 20, 64 << 20},
		{"sctp_min_cwnd_bytes", &n.SCTPMinCwndBytes, 128 << 10, 16 << 20},
		{"sctp_cwnd_ca_step_bytes", &n.SCTPCwndCAStepBytes, 32 << 10, 16 << 20},
		{"sctp_rto_max_ms", &n.SCTPRTOMaxMS, 1500, 60000},
		{"session_limit", &n.SessionLimit, DefaultSessionLimit, HardSessionLimit},
	} {
		if *field.value < 0 || *field.value > field.maximum {
			return Network{}, fmt.Errorf("network.%s must be between 1 and %d, or 0 for the default", field.name, field.maximum)
		}
		if *field.value == 0 {
			*field.value = field.fallback
		}
	}
	if n.STUNServers != nil {
		n.STUNServers = append([]string{}, n.STUNServers...)
	}
	if n.EnableQUIC != nil {
		v := *n.EnableQUIC
		n.EnableQUIC = &v
	}
	for _, server := range n.STUNServers {
		u, err := stun.ParseURI(server)
		if err != nil || (u.Scheme != stun.SchemeTypeSTUN && u.Scheme != stun.SchemeTypeSTUNS) {
			return Network{}, fmt.Errorf("network.stun_servers contains an invalid STUN URL")
		}
	}
	return n, nil
}

// DefaultSTUNServers is a last-resort compatibility list when the gateway did
// not supply usable STUN URLs. It must not be materialized into config defaults:
// doing so turns automatic discovery into an explicit override after a save.
func DefaultSTUNServers() []string {
	return []string{"stun:61.174.14.99:2580", "stun:61.153.100.69:2480", "stun:61.153.100.70:2480"}
}

// BoolPtr returns a pointer to v for optional tri-state boolean settings.
func BoolPtr(v bool) *bool { return &v }

// QUICEnabled reports whether QUIC TCP forwarding is enabled, falling back to
// defaultEnabled when EnableQUIC is omitted/nil.
func (n Network) QUICEnabled(defaultEnabled bool) bool {
	if n.EnableQUIC != nil {
		return *n.EnableQUIC
	}
	return defaultEnabled
}

// Defaults returns the validated compatibility defaults for library callers.
func Defaults() Network {
	n, _ := (Network{}).Resolve()
	return n
}

func ValidateAPIURL(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("api_base_url must be an HTTP(S) URL without credentials, query or fragment")
	}
	return nil
}
