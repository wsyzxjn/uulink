// Package dashboard implements the shared native desktop and browser UI.
package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/wsyzxjn/uulink/internal/control"
	"github.com/wsyzxjn/uulink/pkg/logging"
)

type Node struct {
	Name, URL, Token string
}

func (n Node) normalized() (Node, error) {
	n.URL = strings.TrimRight(strings.TrimSpace(n.URL), "/")
	n.Token = strings.TrimSpace(n.Token)
	n.Name = strings.TrimSpace(n.Name)
	if !strings.Contains(n.URL, "://") {
		n.URL = "http://" + n.URL
	}
	u, err := url.Parse(n.URL)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return Node{}, errors.New("请填写完整的 HTTP 或 HTTPS 控制 API 地址")
	}
	if n.Token == "" {
		return Node{}, errors.New("请填写控制 API 令牌")
	}
	if n.Name == "" {
		n.Name = u.Host
	}
	return n, nil
}

var client = &http.Client{Timeout: 20 * time.Second}

func (n Node) request(method, path string, body, result any) error {
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			return err
		}
	}
	req, err := http.NewRequest(method, n.URL+"/api/"+path, &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+n.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	dec := json.NewDecoder(res.Body)
	if res.StatusCode == http.StatusUnauthorized {
		return errors.New("令牌无效，请检查节点的 API 令牌")
	}
	if res.StatusCode/100 != 2 {
		var msg struct{ Error string }
		if dec.Decode(&msg) == nil && msg.Error != "" {
			return errors.New(msg.Error)
		}
		return errors.New(res.Status)
	}
	if result == nil {
		return nil
	}
	return dec.Decode(result)
}

type status struct {
	APIVersion              int `json:"api_version"`
	Hostname, Version, GOOS string
	HasJWT                  bool   `json:"has_jwt"`
	CustomCode              string `json:"custom_code"`
	AllowLAN                bool   `json:"allow_lan"`
	UserID                  string `json:"user_id"`
	Mappings                int    `json:"mappings_count"`
	Active                  int    `json:"active_tunnels"`
	QUIC                    bool   `json:"quic_available"`
}

type accountState struct {
	Valid  bool   `json:"valid"`
	UserID string `json:"user_id"`
	Error  string `json:"error"`
}

func (n Node) readAccount() accountState {
	var account accountState
	if err := n.request("GET", "account", nil, &account); err != nil {
		return accountState{Error: err.Error()}
	}
	return account
}

type tunnel struct {
	ID, Kind, Label, Status string
	Official                bool    `json:"official"`
	ShareID                 string  `json:"share_id"`
	Code                    string  `json:"share_code"`
	CustomCode              string  `json:"custom_code"`
	AllowedPorts            string  `json:"allowed_ports"`
	LastError               string  `json:"last_error"`
	Transport               string  `json:"transport"`
	Mode                    string  `json:"path_mode"`
	Sessions                int     `json:"sessions"`
	RTT                     float64 `json:"rtt_ms"`
	Tx                      uint64  `json:"tx_bps"`
	Rx                      uint64  `json:"rx_bps"`
	Rules                   []struct {
		Protocol, LocalHost, TargetHost string
		LocalPort, TargetPort           int
	}
}

type qrState struct {
	Active        bool
	Status, Error string
	URL           string `json:"qrcode_url"`
}

type snapshot struct {
	status
	Tunnels []tunnel
	Entries []logging.Entry
	QR      qrState
}

func (n Node) readStatus() (status, error) {
	var s status
	err := n.request("GET", "status", nil, &s)
	if err == nil && s.APIVersion == 0 {
		err = fmt.Errorf("%s 未返回 UULink 节点信息", n.URL)
	}
	return s, err
}

func (n Node) poll(logs, qr bool) (snapshot, error) {
	var s snapshot
	var err error
	s.status, err = n.readStatus()
	if err != nil {
		return s, err
	}
	if err = n.request("GET", "tunnels", nil, &s); err != nil {
		return s, err
	}
	if logs {
		err = n.request("GET", "logs", nil, &s)
	}
	if err == nil && qr {
		err = n.request("GET", "auth/qr/status", nil, &s.QR)
	}
	return s, err
}

type deviceList struct{ Devices []control.Device }
