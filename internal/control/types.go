// Package control defines wire types shared by the control API and its clients.
package control

import "github.com/wsyzxjn/uulink/pkg/auth"

type StartTunnelRequest struct {
	Official      bool               `json:"official"`
	Kind          string             `json:"kind"` // serve, connect, share_serve, share_join
	Label         string             `json:"label"`
	DeviceID      string             `json:"device_id"`
	ConfigURL     string             `json:"config_url"`
	ShareID       string             `json:"share_id"`
	ShareCode     string             `json:"share_code"`
	Custom        bool               `json:"custom"`
	CustomCode    string             `json:"custom_code"`
	AuthMode      string             `json:"auth_mode"`
	UseAccount    bool               `json:"use_account"`
	PublishURL    string             `json:"publish_url"`
	PublishSecret string             `json:"publish_secret"`
	Transport     string             `json:"transport"`
	P2PTimeoutSec int                `json:"p2p_timeout_seconds"`
	Sessions      string             `json:"sessions"`
	AllowLAN      bool               `json:"allow_lan"`
	AllowedPorts  string             `json:"allowed_ports"`
	LanDiscovery  bool               `json:"lan_discovery"`
	LanMotd       string             `json:"lan_motd"`
	Mappings      []auth.PortMapping `json:"mappings"`
	UseConfigMap  bool               `json:"use_config_mappings"`
}

type Device struct {
	DeviceID    string `json:"device_id"`
	Alias       string `json:"alias"`
	Status      string `json:"status"`
	Platform    int    `json:"platform"`
	ClientID    string `json:"client_id"`
	VersionName string `json:"version_name"`
	IsCurrent   bool   `json:"is_current"`
}
