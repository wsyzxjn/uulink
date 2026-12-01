package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/wsyzxjn/uulink/pkg/api"
	"github.com/wsyzxjn/uulink/pkg/auth"
	"github.com/wsyzxjn/uulink/pkg/logging"
	"github.com/wsyzxjn/uulink/pkg/peer"
	"github.com/wsyzxjn/uulink/pkg/settings"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

const defaultAPIListen = "127.0.0.1:19800"

type managedTunnel struct {
	ID           string        `json:"id"`
	Kind         string        `json:"kind"` // serve, connect, share_serve, share_join
	Label        string        `json:"label"`
	Status       string        `json:"status"` // starting, running, reconnecting, stopped, error
	DeviceID     string        `json:"device_id,omitempty"`
	ShareID      string        `json:"share_id,omitempty"`
	ShareCode    string        `json:"share_code,omitempty"`
	CustomCode   string        `json:"custom_code,omitempty"`
	AuthMode     string        `json:"auth_mode,omitempty"`
	Transport    string        `json:"transport,omitempty"`
	ConfigURL    string        `json:"config_url,omitempty"`
	Sessions     int           `json:"sessions"`
	Rules        []tunnel.Rule `json:"rules"`
	AllowLAN     bool          `json:"allow_lan"`
	LanDiscovery bool          `json:"lan_discovery"`
	LanMotd      string        `json:"lan_motd,omitempty"`
	PublishURL   string        `json:"publish_url,omitempty"`
	StartedAt    string        `json:"started_at"`
	LastError    string        `json:"last_error,omitempty"`
	Restarts     int           `json:"restarts"`

	PathMode       string             `json:"path_mode,omitempty"`
	RTTMs          float64            `json:"rtt_ms,omitempty"`
	SCTP           *peer.SCTPStats    `json:"sctp,omitempty"`
	SessionStats   []sessionTelemetry `json:"session_stats,omitempty"`
	ActiveSessions int                `json:"active_sessions"`
	ActiveStreams  int                `json:"active_streams"`
	TotalStreams   uint64             `json:"total_streams"`
	UDPDropped     uint64             `json:"udp_ingress_dropped"`
	BytesSent      uint64             `json:"bytes_sent"`
	BytesReceived  uint64             `json:"bytes_received"`
	TxBps          uint64             `json:"tx_bps"`
	RxBps          uint64             `json:"rx_bps"`
	LocalAddr      string             `json:"local_addr,omitempty"`
	RemoteAddr     string             `json:"remote_addr,omitempty"`

	cancel    context.CancelFunc   `json:"-"`
	telemetry *tunnelTelemetrySink `json:"-"`
	request   startTunnelRequest   `json:"-"`
}

type qrLoginState struct {
	Active    bool   `json:"active"`
	Status    string `json:"status"` // idle, pending, scanned, confirmed, expired, error
	QRCodeURL string `json:"qrcode_url,omitempty"`
	UserID    string `json:"user_id,omitempty"`
	Nickname  string `json:"nickname,omitempty"`
	Error     string `json:"error,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`

	cancel context.CancelFunc `json:"-"`
}

type dashboardServer struct {
	configPath string
	token      string
	startedAt  time.Time

	cfgMu sync.Mutex

	tunnelsMu     sync.RWMutex
	tunnels       map[string]*managedTunnel
	nextTunnelSeq atomic.Uint64

	qrMu sync.Mutex
	qr   qrLoginState
}

func resolveDashboardToken(configToken, envToken string) (token string, generated bool, err error) {
	if tok := strings.TrimSpace(firstNonEmpty(configToken, envToken)); tok != "" {
		return tok, false, nil
	}
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", false, fmt.Errorf("generate api token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), true, nil
}

func ensureControlAPIToken(configPath string, cfg *auth.Config) (token string, generated bool, err error) {
	token, generated, err = resolveDashboardToken(cfg.API.Token, os.Getenv("UULINK_API_TOKEN"))
	if err != nil {
		return "", false, err
	}
	if generated && configPath != "" {
		cfg.API.Token = token
		if err := auth.SaveConfigFile(configPath, cfg); err != nil {
			return "", false, fmt.Errorf("persist generated api token to %s: %w", configPath, err)
		}
	}
	return token, generated, nil
}

// startControlAPIIfEnabled starts the HTTP control API when cfg.API.Enabled is true.
// When disabled (the default), it returns a no-op cleanup function and starts nothing.
func startControlAPIIfEnabled(configPath string, cfg *auth.Config) (*dashboardServer, func(), error) {
	if cfg == nil || !cfg.API.Enabled {
		return nil, func() {}, nil
	}
	token, generated, err := ensureControlAPIToken(configPath, cfg)
	if err != nil {
		return nil, nil, err
	}
	listenAddr := strings.TrimSpace(firstNonEmpty(cfg.API.Listen, defaultAPIListen))
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen control api on %s: %w", listenAddr, err)
	}

	srv := &dashboardServer{
		configPath: configPath,
		token:      token,
		startedAt:  time.Now(),
		tunnels:    make(map[string]*managedTunnel),
		qr:         qrLoginState{Status: "idle"},
	}

	mux := http.NewServeMux()
	srv.registerRoutes(mux)

	httpSrv := &http.Server{
		Addr:              listenAddr,
		Handler:           srv.withMiddleware(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		if serveErr := httpSrv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			logging.Errorf("control api server error: %v", serveErr)
		}
	}()

	logging.Infof("uulink control API listening on http://%s (config=%s)", ln.Addr().String(), configPath)
	logging.Infof("control API Bearer token authentication enabled")
	if generated {
		// Print directly to stderr instead of the in-memory log stream so exported logs never leak the secret.
		fmt.Fprintf(os.Stderr, "[uulink api] Bearer token (generated and saved to %s): %s\n", configPath, srv.token)
	}

	var closeOnce sync.Once
	cleanup := func() {
		closeOnce.Do(func() {
			logging.Infof("control API shutting down...")
			srv.stopAllTunnels()
			srv.cancelQR()
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = httpSrv.Shutdown(shutdownCtx)
		})
	}
	return srv, cleanup, nil
}

// runControlAPIDaemon runs the control API standalone until SIGINT/SIGTERM
// when invoked with no subcommand and api.enabled is true in config.json.
func runControlAPIDaemon(g *globalOptions, cfg *auth.Config) error {
	_, cleanup, err := startControlAPIIfEnabled(g.configPath, cfg)
	if err != nil {
		return err
	}
	defer cleanup()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
	return nil
}

// registerPrimaryTunnel exposes the active CLI tunnel (from serve/connect/share)
// inside the embedded control API server alongside any dynamically started tunnels.
func (s *dashboardServer) registerPrimaryTunnel(meta managedTunnel, sink *tunnelTelemetrySink, cancel context.CancelFunc) (onEvent func(string, error), onShareReady func(string, string)) {
	if s == nil {
		return nil, nil
	}
	const primaryID = "primary"
	meta.ID = primaryID
	if meta.Status == "" {
		meta.Status = "starting"
	}
	if meta.StartedAt == "" {
		meta.StartedAt = time.Now().Format(time.RFC3339)
	}
	meta.telemetry = sink
	meta.cancel = cancel

	s.tunnelsMu.Lock()
	s.tunnels[primaryID] = &meta
	s.tunnelsMu.Unlock()

	onEvent = func(status string, runErr error) {
		s.tunnelsMu.Lock()
		defer s.tunnelsMu.Unlock()
		if cur, ok := s.tunnels[primaryID]; ok {
			cur.Status = status
			if runErr != nil {
				cur.LastError = runErr.Error()
				if status == "reconnecting" {
					cur.Restarts++
				}
			} else if status == "running" {
				cur.LastError = ""
			}
		}
	}
	onShareReady = func(connectID, connectCode string) {
		s.tunnelsMu.Lock()
		defer s.tunnelsMu.Unlock()
		if cur, ok := s.tunnels[primaryID]; ok {
			cur.ShareID = connectID
			cur.ShareCode = connectCode
		}
	}
	return onEvent, onShareReady
}

// runWithControlAPI wraps a long-running CLI tunnel command so that when
// cfg.API.Enabled is true, the HTTP control API starts in the same process and
// reports live telemetry for the primary tunnel.
func runWithControlAPI(
	g *globalOptions,
	cfg *auth.Config,
	meta managedTunnel,
	run func(ctx context.Context, onEvent func(string, error), onShareReady func(string, string)) error,
) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		stop()
	}()

	srv, cleanup, err := startControlAPIIfEnabled(g.configPath, cfg)
	if err != nil {
		return err
	}
	defer cleanup()

	var onEvent func(string, error)
	var onShareReady func(string, string)
	runCtx := ctx
	if srv != nil {
		sink := &tunnelTelemetrySink{}
		tunnelCtx, cancelTunnel := context.WithCancel(withTelemetrySink(ctx, sink))
		defer cancelTunnel()
		runCtx = tunnelCtx
		onEvent, onShareReady = srv.registerPrimaryTunnel(meta, sink, cancelTunnel)
	}
	return run(runCtx, onEvent, onShareReady)
}

func (s *dashboardServer) registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/status", s.handleStatus)
	mux.HandleFunc("/api/account", s.handleAccount)
	mux.HandleFunc("/api/auth/qr/start", s.handleQRStart)
	mux.HandleFunc("/api/auth/qr/status", s.handleQRStatus)
	mux.HandleFunc("/api/auth/qr/cancel", s.handleQRCancel)
	mux.HandleFunc("/api/auth/sms/send", s.handleSMSSend)
	mux.HandleFunc("/api/auth/sms/login", s.handleSMSLogin)
	mux.HandleFunc("/api/auth/logout", s.handleLogout)
	mux.HandleFunc("/api/devices", s.handleDevices)
	mux.HandleFunc("/api/config", s.handleConfig)
	mux.HandleFunc("/api/tunnels", s.handleTunnels)
	mux.HandleFunc("/api/tunnels/", s.handleTunnelByID)
	mux.HandleFunc("/api/share/info", s.handleShareInfo)
	mux.HandleFunc("/api/logs", s.handleLogs)
	mux.HandleFunc("/api/logs/stream", s.handleLogsStream)
	mux.HandleFunc("/", s.handleRoot)
}

func (s *dashboardServer) checkAuth(r *http.Request) bool {
	if s.token == "" {
		return false
	}
	var provided string
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authHeader) > 7 && strings.EqualFold(authHeader[:7], "Bearer ") {
		provided = strings.TrimSpace(authHeader[7:])
	} else if r.URL.Path == "/api/logs/stream" {
		provided = strings.TrimSpace(r.URL.Query().Get("token"))
	}
	if provided == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(s.token)) == 1
}

func (s *dashboardServer) withMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
			if strings.EqualFold(r.Header.Get("Access-Control-Request-Private-Network"), "true") {
				w.Header().Set("Access-Control-Allow-Private-Network", "true")
			}
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if !s.checkAuth(r) {
				w.Header().Set("WWW-Authenticate", `Bearer realm="uulink-dashboard"`)
				writeError(w, http.StatusUnauthorized, "unauthorized: invalid or missing token")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *dashboardServer) loadConfigLocked() (*auth.Config, error) {
	return auth.LoadOrInitConfigFile(s.configPath)
}

func (s *dashboardServer) readConfig() (*auth.Config, error) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	return s.loadConfigLocked()
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func decodeBody(r *http.Request, dst any) error {
	defer r.Body.Close()
	data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}
	return json.Unmarshal(data, dst)
}

func (s *dashboardServer) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	cfg, err := s.readConfig()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	hostname, _ := cfg.EffectiveHostname()
	activeCount := 0
	s.tunnelsMu.RLock()
	for _, t := range s.tunnels {
		if t.Status == "running" || t.Status == "starting" || t.Status == "reconnecting" {
			activeCount++
		}
	}
	totalTunnels := len(s.tunnels)
	s.tunnelsMu.RUnlock()

	sessionMode := cfg.SessionMode
	if sessionMode == "" {
		sessionMode = "auto"
	}
	sessions := cfg.Sessions
	if sessions == 0 {
		sessions = 4
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"api_version":    1,
		"version":        Version,
		"commit":         GitCommit,
		"build_date":     BuildDate,
		"version_full":   formatVersion(),
		"goos":           runtime.GOOS,
		"goarch":         runtime.GOARCH,
		"config_path":    s.configPath,
		"uptime_seconds": int64(time.Since(s.startedAt).Seconds()),
		"log_level":      strings.ToLower(logging.CurrentLevel().String()),
		"hostname":       hostname,
		"platform":       cfg.Identity().Platform,
		"client_id":      cfg.ClientID,
		"device_id":      cfg.DeviceID,
		"user_id":        cfg.UserID,
		"has_jwt":        cfg.JWT != "",
		"unbound_device": cfg.UnboundDeviceID,
		"share_id":       cfg.ShareID,
		"custom_code":    cfg.CustomCode,
		"session_mode":   sessionMode,
		"sessions":       sessions,
		"allow_lan":      cfg.AllowLAN,
		"allowed_ports":  cfg.AllowedPorts,
		"mappings_count": len(cfg.Mappings),
		"active_tunnels": activeCount,
		"total_tunnels":  totalTunnels,
	})
}

func (s *dashboardServer) handleAccount(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	cfg, err := s.readConfig()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	hostname, _ := cfg.EffectiveHostname()
	if cfg.JWT == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"logged_in": false,
			"valid":     false,
			"device_id": cfg.DeviceID,
			"client_id": cfg.ClientID,
			"hostname":  hostname,
		})
		return
	}
	client := api.NewClient(cfg)
	state, err := client.GetLoginStateContext(r.Context())
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"logged_in": true,
			"valid":     false,
			"user_id":   cfg.UserID,
			"device_id": cfg.DeviceID,
			"client_id": cfg.ClientID,
			"hostname":  hostname,
			"error":     err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"logged_in": state.Valid,
		"valid":     state.Valid,
		"user_id":   firstNonEmpty(state.UserID, cfg.UserID),
		"nickname":  state.Nickname,
		"device_id": cfg.DeviceID,
		"client_id": cfg.ClientID,
		"hostname":  hostname,
	})
}

func (s *dashboardServer) cancelQR() {
	s.qrMu.Lock()
	defer s.qrMu.Unlock()
	if s.qr.cancel != nil {
		s.qr.cancel()
		s.qr.cancel = nil
	}
	s.qr.Active = false
	if s.qr.Status == "pending" || s.qr.Status == "scanned" {
		s.qr.Status = "idle"
	}
}

func (s *dashboardServer) handleQRStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	s.cancelQR()

	s.cfgMu.Lock()
	cfg, err := s.loadConfigLocked()
	if err != nil {
		s.cfgMu.Unlock()
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	loginDeviceName, err := cfg.EffectiveHostname()
	if err != nil {
		s.cfgMu.Unlock()
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	client := api.NewClient(cfg)
	guest, err := ensureBootstrapGuest(client, cfg, s.configPath, loginDeviceName)
	s.cfgMu.Unlock()
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("初始化访客会话失败: %v", err))
		return
	}
	info, err := client.GenerateQRCodeLoginWithGuestContext(r.Context(), guest)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("生成登录二维码失败: %v", err))
		return
	}

	pollCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	s.qrMu.Lock()
	s.qr = qrLoginState{
		Active:    true,
		Status:    "pending",
		QRCodeURL: info.QRCodeJumpURL,
		UpdatedAt: time.Now().Format(time.RFC3339),
		cancel:    cancel,
	}
	snapshot := s.qr
	s.qrMu.Unlock()

	logging.Infof("[dashboard] QR login session started")

	go func() {
		defer cancel()
		for {
			if pollCtx.Err() != nil {
				s.qrMu.Lock()
				if s.qr.Active && (s.qr.Status == "pending" || s.qr.Status == "scanned") {
					s.qr.Active = false
					if errors.Is(pollCtx.Err(), context.DeadlineExceeded) {
						s.qr.Status = "expired"
						s.qr.Error = "二维码已过期，请刷新重试"
					} else {
						s.qr.Status = "idle"
					}
					s.qr.UpdatedAt = time.Now().Format(time.RFC3339)
				}
				s.qrMu.Unlock()
				return
			}
			status, err := client.QRCodeLoginStatusWithGuestContext(pollCtx, guest, info)
			if err != nil {
				if pollCtx.Err() != nil {
					return
				}
				var respErr *api.ResponseError
				if errors.As(err, &respErr) {
					s.qrMu.Lock()
					s.qr.Active = false
					if respErr.Code == api.CodeQRCodeExpired {
						s.qr.Status = "expired"
					} else {
						s.qr.Status = "error"
					}
					s.qr.Error = respErr.Error()
					s.qr.UpdatedAt = time.Now().Format(time.RFC3339)
					s.qrMu.Unlock()
					return
				}
				time.Sleep(2 * time.Second)
				continue
			}

			if status.LoginStatus == 4 {
				loginRes, err := client.LoginByQRCodeWithGuestContext(pollCtx, guest, info)
				if err != nil {
					s.qrMu.Lock()
					s.qr.Active = false
					s.qr.Status = "error"
					s.qr.Error = err.Error()
					s.qr.UpdatedAt = time.Now().Format(time.RFC3339)
					s.qrMu.Unlock()
					return
				}
				s.cfgMu.Lock()
				latestCfg, loadErr := s.loadConfigLocked()
				if loadErr == nil {
					refreshed, persistErr := persistLogin(api.NewClient(latestCfg), latestCfg, s.configPath, loginRes.Token)
					s.cfgMu.Unlock()
					if persistErr != nil {
						s.qrMu.Lock()
						s.qr.Active = false
						s.qr.Status = "error"
						s.qr.Error = persistErr.Error()
						s.qr.UpdatedAt = time.Now().Format(time.RFC3339)
						s.qrMu.Unlock()
						return
					}
					logging.Infof("[dashboard] QR login confirmed for %q", refreshed.Nickname)
					s.qrMu.Lock()
					s.qr.Active = false
					s.qr.Status = "confirmed"
					s.qr.UserID = refreshed.UserID
					s.qr.Nickname = refreshed.Nickname
					s.qr.Error = ""
					s.qr.UpdatedAt = time.Now().Format(time.RFC3339)
					s.qrMu.Unlock()
					return
				}
				s.cfgMu.Unlock()
				return
			}

			if status.LoginStatus != 0 || status.Token != "" {
				s.qrMu.Lock()
				if s.qr.Active {
					s.qr.Status = "scanned"
					s.qr.UpdatedAt = time.Now().Format(time.RFC3339)
				}
				s.qrMu.Unlock()
			}
		}
	}()

	writeJSON(w, http.StatusOK, snapshot)
}

func (s *dashboardServer) handleQRStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	s.qrMu.Lock()
	snapshot := s.qr
	s.qrMu.Unlock()
	writeJSON(w, http.StatusOK, snapshot)
}

func (s *dashboardServer) handleQRCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	s.cancelQR()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *dashboardServer) handleSMSSend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		CountryCode string `json:"country_code"`
		Mobile      string `json:"mobile"`
	}
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Mobile) == "" {
		writeError(w, http.StatusBadRequest, "手机号不能为空")
		return
	}
	if req.CountryCode == "" {
		req.CountryCode = "+86"
	}
	cfg, err := s.readConfig()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	resp, err := api.NewClient(cfg).RequestMobileCodeContext(r.Context(), req.CountryCode, strings.TrimSpace(req.Mobile))
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "msg": resp["msg"]})
}

func (s *dashboardServer) handleSMSLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		CountryCode string `json:"country_code"`
		Mobile      string `json:"mobile"`
		Code        string `json:"code"`
	}
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Mobile) == "" || strings.TrimSpace(req.Code) == "" {
		writeError(w, http.StatusBadRequest, "手机号和验证码不能为空")
		return
	}
	if req.CountryCode == "" {
		req.CountryCode = "+86"
	}
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	cfg, err := s.loadConfigLocked()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	client := api.NewClient(cfg)
	loginRes, err := client.LoginByMobileContext(r.Context(), req.CountryCode, strings.TrimSpace(req.Mobile), strings.TrimSpace(req.Code))
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	state, err := persistLogin(client, cfg, s.configPath, loginRes.Token)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	logging.Infof("[dashboard] mobile login confirmed for %q", state.Nickname)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"user_id":  state.UserID,
		"nickname": state.Nickname,
	})
}

func (s *dashboardServer) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	cfg, err := s.loadConfigLocked()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	cfg.JWT = ""
	cfg.UserID = ""
	cfg.GuestID = ""
	if err := auth.SaveConfigFile(s.configPath, cfg); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	logging.Infof("[dashboard] account logged out")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *dashboardServer) handleDevices(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	cfg, err := s.readConfig()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if cfg.JWT == "" {
		writeJSON(w, http.StatusOK, map[string]any{"devices": []any{}, "requires_login": true})
		return
	}
	devices, err := api.NewClient(cfg).GetDeviceListContext(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	type deviceDTO struct {
		DeviceID    string `json:"device_id"`
		Alias       string `json:"alias"`
		Status      string `json:"status"`
		Platform    int    `json:"platform"`
		ClientID    string `json:"client_id"`
		VersionName string `json:"version_name"`
		IsCurrent   bool   `json:"is_current"`
	}
	out := make([]deviceDTO, 0, len(devices))
	for _, d := range devices {
		out = append(out, deviceDTO{
			DeviceID:    d.DeviceID,
			Alias:       d.Alias,
			Status:      d.Status,
			Platform:    d.Platform,
			ClientID:    d.ClientID,
			VersionName: d.VersionName,
			IsCurrent:   cfg.DeviceID != "" && d.DeviceID == cfg.DeviceID,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": out, "requires_login": false})
}

type configPayload struct {
	Hostname     string             `json:"hostname"`
	Platform     int                `json:"platform"`
	AllowLAN     bool               `json:"allow_lan"`
	AllowedPorts []int              `json:"allowed_ports"`
	SessionMode  string             `json:"session_mode"`
	Sessions     int                `json:"sessions"`
	CustomCode   string             `json:"custom_code"`
	ShareID      string             `json:"share_id"`
	ShareCode    string             `json:"share_code"`
	Mappings     []auth.PortMapping `json:"mappings"`
	Network      settings.Network   `json:"network"`
	LogLevel     string             `json:"log_level,omitempty"`
	// Read-only identity metadata
	ClientID        string `json:"client_id"`
	DeviceID        string `json:"device_id"`
	UserID          string `json:"user_id"`
	UnboundDeviceID string `json:"unbound_device_id"`
	HasJWT          bool   `json:"has_jwt"`
}

func (s *dashboardServer) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg, err := s.readConfig()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		mappings := cfg.Mappings
		if mappings == nil {
			mappings = []auth.PortMapping{}
		}
		sessionMode := cfg.SessionMode
		if sessionMode == "" {
			sessionMode = "auto"
		}
		sessions := cfg.Sessions
		if sessions == 0 {
			sessions = 4
		}
		writeJSON(w, http.StatusOK, configPayload{
			Hostname:        cfg.Hostname,
			Platform:        cfg.Platform,
			AllowLAN:        cfg.AllowLAN,
			AllowedPorts:    cfg.AllowedPorts,
			SessionMode:     sessionMode,
			Sessions:        sessions,
			CustomCode:      cfg.CustomCode,
			ShareID:         cfg.ShareID,
			ShareCode:       cfg.ShareCode,
			Mappings:        mappings,
			Network:         cfg.Network,
			LogLevel:        strings.ToLower(logging.CurrentLevel().String()),
			ClientID:        cfg.ClientID,
			DeviceID:        cfg.DeviceID,
			UserID:          cfg.UserID,
			UnboundDeviceID: cfg.UnboundDeviceID,
			HasJWT:          cfg.JWT != "",
		})

	case http.MethodPut:
		var req configPayload
		if err := decodeBody(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON: %v", err))
			return
		}
		s.cfgMu.Lock()
		defer s.cfgMu.Unlock()
		cfg, err := s.loadConfigLocked()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if req.CustomCode != "" {
			if err := api.ValidateCustomShareCode(req.CustomCode); err != nil {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("custom_code: %v", err))
				return
			}
		}
		if req.SessionMode != "" && req.SessionMode != "auto" && req.SessionMode != "manual" {
			writeError(w, http.StatusBadRequest, "session_mode must be 'auto' or 'manual'")
			return
		}
		// Validate mappings before saving
		if _, err := tunnel.BuildRules(req.Mappings, tunnel.CLIMapping{}); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid mappings: %v", err))
			return
		}
		if req.LogLevel != "" {
			lvl, err := logging.ParseLevel(req.LogLevel)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			logging.SetLevel(lvl)
		}

		cfg.Hostname = strings.TrimSpace(req.Hostname)
		cfg.Platform = req.Platform
		cfg.AllowLAN = req.AllowLAN
		cfg.AllowedPorts = req.AllowedPorts
		cfg.SessionMode = req.SessionMode
		cfg.Sessions = req.Sessions
		cfg.CustomCode = strings.TrimSpace(req.CustomCode)
		cfg.ShareID = strings.TrimSpace(req.ShareID)
		cfg.ShareCode = strings.TrimSpace(req.ShareCode)
		cfg.Mappings = req.Mappings
		if req.Network.SessionLimit > 0 || req.Network.APITimeoutSeconds > 0 || req.Network.KeepAliveSeconds > 0 {
			cfg.Network = req.Network
		}

		if err := cfg.Validate(); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := auth.SaveConfigFile(s.configPath, cfg); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		logging.Infof("[dashboard] configuration saved to %s", s.configPath)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

type startTunnelRequest struct {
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

func (s *dashboardServer) handleTunnels(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.tunnelsMu.RLock()
		list := make([]*managedTunnel, 0, len(s.tunnels))
		for _, t := range s.tunnels {
			cp := *t
			if t.telemetry != nil && (t.Status == "running" || t.Status == "starting" || t.Status == "reconnecting") {
				snap := t.telemetry.snapshot()
				cp.PathMode = snap.PathMode
				cp.RTTMs = snap.RTTMs
				cp.SCTP = snap.SCTP
				cp.SessionStats = snap.SessionStats
				cp.ActiveSessions = snap.ActiveSessions
				cp.ActiveStreams = snap.ActiveStreams
				cp.TotalStreams = snap.TotalStreams
				cp.UDPDropped = snap.UDPDropped
				cp.BytesSent = snap.BytesSent
				cp.BytesReceived = snap.BytesReceived
				cp.TxBps = snap.TxBps
				cp.RxBps = snap.RxBps
				cp.LocalAddr = snap.LocalAddr
				cp.RemoteAddr = snap.RemoteAddr
			}
			list = append(list, &cp)
		}
		s.tunnelsMu.RUnlock()
		sort.Slice(list, func(i, j int) bool {
			return list[i].StartedAt > list[j].StartedAt
		})
		writeJSON(w, http.StatusOK, map[string]any{"tunnels": list})

	case http.MethodPost:
		var req startTunnelRequest
		if err := decodeBody(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON: %v", err))
			return
		}
		item, err := s.startTunnel(req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, item)

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *dashboardServer) handleTunnelByID(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/tunnels/")
	if path == "" {
		writeError(w, http.StatusBadRequest, "missing tunnel id")
		return
	}

	if strings.HasSuffix(path, "/restart") {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		id := strings.TrimSuffix(path, "/restart")
		item, err := s.restartTunnel(id)
		if err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "not found") {
				status = http.StatusNotFound
			}
			writeError(w, status, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, item)
		return
	}

	id := path
	if id == "" {
		writeError(w, http.StatusBadRequest, "missing tunnel id")
		return
	}
	switch r.Method {
	case http.MethodDelete:
		s.tunnelsMu.Lock()
		t, ok := s.tunnels[id]
		if !ok {
			s.tunnelsMu.Unlock()
			writeError(w, http.StatusNotFound, "tunnel not found")
			return
		}
		if t.cancel != nil {
			t.cancel()
		}
		if r.URL.Query().Get("remove") == "true" || t.Status == "stopped" || t.Status == "error" {
			delete(s.tunnels, id)
		} else {
			t.Status = "stopped"
		}
		s.tunnelsMu.Unlock()
		logging.Infof("[dashboard] stopped tunnel %s (%s)", id, t.Kind)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *dashboardServer) startTunnel(req startTunnelRequest) (*managedTunnel, error) {
	cfg, err := s.readConfig()
	if err != nil {
		return nil, err
	}
	// Work on a shallow copy so concurrent sessions do not race on cfg mutations.
	cfgCopy := *cfg

	var mappings []auth.PortMapping
	if len(req.Mappings) > 0 {
		mappings = req.Mappings
	} else if req.UseConfigMap || len(cfgCopy.Mappings) > 0 {
		mappings = cfgCopy.Mappings
	}
	rules, err := tunnel.BuildRules(mappings, tunnel.CLIMapping{})
	if err != nil {
		return nil, fmt.Errorf("invalid mappings: %w", err)
	}
	policy, err := buildSecurityPolicy(&cfgCopy, req.AllowLAN, req.AllowedPorts)
	if err != nil {
		return nil, err
	}
	sessPol, err := resolveSessionPolicy(req.Sessions, cfgCopy.SessionMode, cfgCopy.Sessions, cfgCopy.Network.SessionLimit)
	if err != nil {
		return nil, err
	}

	transportStr := firstNonEmpty(req.Transport, "auto")
	transportMode, err := peer.ParseTransportMode(transportStr)
	if err != nil {
		return nil, err
	}
	p2pTimeout := defaultP2PTimeout
	if req.P2PTimeoutSec > 0 {
		p2pTimeout = time.Duration(req.P2PTimeoutSec) * time.Second
	}

	seq := s.nextTunnelSeq.Add(1)
	id := fmt.Sprintf("tun-%d", seq)
	sink := &tunnelTelemetrySink{}
	ctx, cancel := context.WithCancel(withTelemetrySink(context.Background(), sink))

	mt := &managedTunnel{
		ID:           id,
		Kind:         req.Kind,
		Label:        req.Label,
		Status:       "starting",
		DeviceID:     strings.TrimSpace(req.DeviceID),
		ShareID:      strings.TrimSpace(req.ShareID),
		ShareCode:    strings.TrimSpace(req.ShareCode),
		CustomCode:   strings.TrimSpace(req.CustomCode),
		AuthMode:     firstNonEmpty(req.AuthMode, "temporary"),
		Transport:    string(transportMode),
		ConfigURL:    strings.TrimSpace(req.ConfigURL),
		Sessions:     sessPol.target,
		Rules:        rules,
		AllowLAN:     policy.AllowLAN,
		LanDiscovery: req.LanDiscovery,
		LanMotd:      req.LanMotd,
		PublishURL:   strings.TrimSpace(req.PublishURL),
		StartedAt:    time.Now().Format(time.RFC3339),
		cancel:       cancel,
		telemetry:    sink,
		request:      req,
	}

	updateState := func(status string, runErr error) {
		s.tunnelsMu.Lock()
		defer s.tunnelsMu.Unlock()
		if cur, ok := s.tunnels[id]; ok {
			cur.Status = status
			if runErr != nil {
				cur.LastError = runErr.Error()
				if status == "reconnecting" {
					cur.Restarts++
				}
			} else if status == "running" {
				cur.LastError = ""
			}
		}
	}

	var runFn func() error
	client := api.NewClient(&cfgCopy)

	switch req.Kind {
	case "serve":
		if cfgCopy.JWT == "" {
			cancel()
			return nil, fmt.Errorf("请先登录 UU 远程账号再启动同账号被控端 (serve)")
		}
		if mt.Label == "" {
			hostname, _ := cfgCopy.EffectiveHostname()
			mt.Label = fmt.Sprintf("被控服务 · %s", hostname)
		}
		runFn = func() error {
			return recoverTunnelContext(ctx, updateState, func(runCtx context.Context, ready func()) error {
				return doServe(runCtx, client, &cfgCopy, rules, s.configPath, "", policy, sessPol.target, ready)
			})
		}

	case "connect":
		if mt.ConfigURL != "" {
			if mt.Label == "" {
				mt.Label = fmt.Sprintf("远程配置 · %s", mt.ConfigURL)
			}
			remoteOpts := remoteConfigOptions{
				url:            mt.ConfigURL,
				lanDiscovery:   req.LanDiscovery,
				lanMotd:        req.LanMotd,
				p2pTimeout:     p2pTimeout,
				targetSessions: sessPol.target,
			}
			runFn = func() error {
				return runWithRelayFallbackContext(ctx, transportMode, p2pTimeout, updateState, func(runCtx context.Context, mode peer.TransportMode, ready func()) error {
					remoteOpts.transportMode = mode
					remoteOpts.onReady = ready
					return runRemoteConfigController(runCtx, client, &cfgCopy, policy, remoteOpts)
				})
			}
		} else {
			if cfgCopy.JWT == "" {
				cancel()
				return nil, fmt.Errorf("请先登录 UU 远程账号再连接同账号设备")
			}
			if mt.DeviceID == "" {
				cancel()
				return nil, fmt.Errorf("请选择目标设备 ID")
			}
			if mt.Label == "" {
				mt.Label = fmt.Sprintf("设备隧道 · %s", mt.DeviceID)
			}
			ctrlOpts := controllerOptions{
				deviceID:       mt.DeviceID,
				targetSessions: sessPol.target,
				rules:          rules,
				lanDiscovery:   req.LanDiscovery,
				lanMotd:        req.LanMotd,
				configPath:     s.configPath,
				p2pTimeout:     p2pTimeout,
			}
			runFn = func() error {
				return runWithRelayFallbackContext(ctx, transportMode, p2pTimeout, updateState, func(runCtx context.Context, mode peer.TransportMode, ready func()) error {
					ctrlOpts.transportMode = mode
					ctrlOpts.onReady = ready
					return runController(runCtx, client, &cfgCopy, policy, ctrlOpts)
				})
			}
		}

	case "share_serve":
		authMode, err := api.ParseShareAuthMode(mt.AuthMode)
		if err != nil {
			cancel()
			return nil, err
		}
		customCode := firstNonEmpty(mt.CustomCode, "")
		useCustom := req.Custom || customCode != ""
		if useCustom && authMode == api.ShareAuthTemporary {
			authMode = api.ShareAuthCustom
			mt.AuthMode = "custom"
		}
		if customCode != "" {
			if err := api.ValidateCustomShareCode(customCode); err != nil {
				cancel()
				return nil, fmt.Errorf("自定义验证码无效: %w", err)
			}
		}
		if useCustom && customCode == "" {
			customCode, err = api.GenerateCustomShareCode()
			if err != nil {
				cancel()
				return nil, err
			}
		}
		mt.CustomCode = customCode
		if mt.Label == "" {
			if useCustom {
				mt.Label = "远程协助 · 固定验证码"
			} else {
				mt.Label = "远程协助 · 临时协助码"
			}
		}
		shareOpts := guestShareOptions{
			AuthMode:      authMode,
			CustomCode:    customCode,
			ConfigPath:    s.configPath,
			PublishURL:    mt.PublishURL,
			PublishSecret: req.PublishSecret,
			OnShareReady: func(connectID, connectCode string) {
				s.tunnelsMu.Lock()
				if cur, ok := s.tunnels[id]; ok {
					cur.ShareID = connectID
					cur.ShareCode = connectCode
				}
				s.tunnelsMu.Unlock()
			},
		}
		runFn = func() error {
			return recoverTunnelContext(ctx, updateState, func(runCtx context.Context, ready func()) error {
				if req.UseAccount {
					return doGuestServe(runCtx, client, &cfgCopy, rules, "", shareOpts, policy, sessPol.target, ready)
				}
				return doUnboundGuestServe(runCtx, client, &cfgCopy, rules, "", shareOpts, policy, sessPol.target, ready)
			})
		}

	case "share_join":
		if cfgCopy.JWT == "" {
			cancel()
			return nil, fmt.Errorf("控制端加入远程协助需要先登录 UU 远程账号")
		}
		shareID := firstNonEmpty(mt.ShareID, cfgCopy.ShareID)
		shareCode := firstNonEmpty(mt.ShareCode, mt.CustomCode, cfgCopy.CustomCode, cfgCopy.ShareCode)
		if shareID == "" || shareCode == "" {
			cancel()
			return nil, fmt.Errorf("请输入协助连接 ID 和验证码")
		}
		mt.ShareID = shareID
		mt.ShareCode = shareCode
		if mt.Label == "" {
			mt.Label = fmt.Sprintf("远程协助连接 · %s", shareID)
		}
		ctrlOpts := controllerOptions{
			shareJoin:      true,
			shareID:        shareID,
			shareCode:      shareCode,
			targetSessions: sessPol.target,
			rules:          rules,
			lanDiscovery:   req.LanDiscovery,
			lanMotd:        req.LanMotd,
			configPath:     s.configPath,
			p2pTimeout:     p2pTimeout,
		}
		runFn = func() error {
			return runWithRelayFallbackContext(ctx, transportMode, p2pTimeout, updateState, func(runCtx context.Context, mode peer.TransportMode, ready func()) error {
				ctrlOpts.transportMode = mode
				ctrlOpts.onReady = ready
				return runController(runCtx, client, &cfgCopy, policy, ctrlOpts)
			})
		}

	default:
		cancel()
		return nil, fmt.Errorf("unsupported tunnel kind %q", req.Kind)
	}

	s.tunnelsMu.Lock()
	s.tunnels[id] = mt
	snapshot := *mt
	s.tunnelsMu.Unlock()

	logging.Infof("[dashboard] starting tunnel %s (%s: %s)", id, mt.Kind, mt.Label)

	go func() {
		err := runFn()
		if err != nil {
			logging.Errorf("[dashboard] tunnel %s exited with error: %v", id, err)
			updateState("error", err)
		} else {
			updateState("stopped", nil)
		}
	}()

	return &snapshot, nil
}

func (s *dashboardServer) stopAllTunnels() {
	s.tunnelsMu.Lock()
	defer s.tunnelsMu.Unlock()
	for _, t := range s.tunnels {
		if t.cancel != nil {
			t.cancel()
		}
		t.Status = "stopped"
	}
}

func (s *dashboardServer) restartTunnel(id string) (*managedTunnel, error) {
	s.tunnelsMu.Lock()
	t, ok := s.tunnels[id]
	if !ok {
		s.tunnelsMu.Unlock()
		return nil, fmt.Errorf("tunnel not found")
	}
	if t.request.Kind == "" {
		s.tunnelsMu.Unlock()
		return nil, fmt.Errorf("primary CLI tunnel is managed by process lifecycle")
	}
	req := t.request
	cancel := t.cancel
	delete(s.tunnels, id)
	s.tunnelsMu.Unlock()

	if cancel != nil {
		cancel()
	}
	logging.Infof("[dashboard] restarting tunnel %s (%s)", id, req.Kind)
	return s.startTunnel(req)
}

func (s *dashboardServer) handleShareInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.ID) == "" {
		writeError(w, http.StatusBadRequest, "connect ID 不能为空")
		return
	}
	cfg, err := s.readConfig()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	resp, err := api.NewClient(cfg).GetShareControlModeContext(r.Context(), strings.TrimSpace(req.ID))
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *dashboardServer) handleLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entries": logging.Recent(300),
		"level":   strings.ToLower(logging.CurrentLevel().String()),
	})
}

func (s *dashboardServer) handleLogsStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch, unsub := logging.Subscribe(128)
	defer unsub()

	// Send initial backlog
	for _, entry := range logging.Recent(100) {
		data, _ := json.Marshal(entry)
		fmt.Fprintf(w, "data: %s\n\n", data)
	}
	flusher.Flush()

	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case entry, open := <-ch:
			if !open {
				return
			}
			data, _ := json.Marshal(entry)
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		case <-keepalive.C:
			fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

func (s *dashboardServer) handleRoot(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"service":     "uulink-control-api",
		"api_version": 1,
	})
}
