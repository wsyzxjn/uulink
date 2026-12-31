package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/wsyzxjn/uulink/pkg/api"
	"github.com/wsyzxjn/uulink/pkg/auth"
	"github.com/wsyzxjn/uulink/pkg/landiscover"
	"github.com/wsyzxjn/uulink/pkg/logging"
	"github.com/wsyzxjn/uulink/pkg/peer"
	"github.com/wsyzxjn/uulink/pkg/signaling"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

type controllerOptions struct {
	official bool
	// deviceID is the target device for a same-account join. It is already
	// resolved against the config and validated by the caller.
	deviceID          string
	controlDeviceID   string
	roomFile          string
	shareJoin         bool
	shareConfirmation bool
	shareControlID    string
	shareGuest        bool
	shareID           string
	shareCode         string
	capability        string
	transportMode     peer.TransportMode
	mixKCP            bool
	sessions          sessionPolicy
	// rules are the local listeners; the caller has validated them.
	rules []tunnel.Rule
	// lanDiscovery announces the first forwarded port as a Minecraft LAN
	// server once the tunnel is up.
	lanDiscovery bool
	lanMotd      string
	configPath   string
	p2pTimeout   time.Duration
	// onReady, when set, is called once the transport is ready.
	onReady func()
}

const (
	defaultP2PTimeout = 12 * time.Second
)

var (
	errP2PTimeout      = errors.New("p2p connection timeout")
	errSignalingClosed = errors.New("signaling connection closed unexpectedly")
)

func runControllerWithFallback(ctx context.Context, client *api.Client, cfg *auth.Config, policy tunnel.SecurityPolicy, options controllerOptions, onEvent func(string, error)) error {
	return runWithRelayFallbackContext(ctx, options.transportMode, options.p2pTimeout, onEvent, func(runCtx context.Context, mode peer.TransportMode, ready func()) error {
		options.transportMode = mode
		options.onReady = ready
		return runController(runCtx, client, cfg, policy, options)
	})
}

func runController(ctx context.Context, client *api.Client, cfg *auth.Config, secPolicy tunnel.SecurityPolicy, options controllerOptions) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	started := time.Now()
	stageStarted := started
	recordStage := func(stage string) {
		now := time.Now()
		logging.Infof("[startup] stage=%s duration_ms=%d total_ms=%d", stage, now.Sub(stageStarted).Milliseconds(), now.Sub(started).Milliseconds())
		stageStarted = now
	}
	transportTimeout := time.Duration(cfg.Network.TransportTimeoutSeconds) * time.Second
	targetDevID := options.deviceID
	rules := options.rules
	var err error

	// Step 1: join the room created by the target device's server
	var room *api.RoomConnectionInfo
	controllerAppControlID := ""
	controllerGuestDeviceID := ""
	if options.shareJoin || options.shareConfirmation {
		logging.Infof("joining share room as controller")
	}
	switch {
	case options.shareConfirmation:
		if options.shareControlID == "" {
			_, controlModeErr := client.GetShareControlModeContext(ctx, options.shareID)
			if controlModeErr != nil {
				logging.Debugf("share control mode query failed: %v", controlModeErr)
			}
		}
		controlID := options.shareControlID
		if options.shareControlID != "" {
			logging.Debugf("using explicit share control_id=%s", controlID)
		} else {
			var err error
			controlID, err = generateAppControlID()
			if err != nil {
				return fmt.Errorf("generate share control id: %w", err)
			}
			logging.Debugf("generated share control_id_length=%d", len(controlID))
		}
		controllerAppControlID = controlID
		room, err = client.JoinRoomByConfirmationContext(ctx, options.shareID, controlID)
		if err != nil {
			var responseErr *api.ResponseError
			if errors.As(err, &responseErr) {
				data, _ := responseErr.Response["data"].(map[string]any)
				logging.Debugf("join room by confirmation error data keys=%v", mapKeys(data))
			}
			return fmt.Errorf("join room by confirmation: %w", err)
		}
	case options.shareJoin:
		room, err = client.JoinRoomByShareCodeContext(ctx, options.shareID, options.shareCode)
		if err != nil {
			var responseErr *api.ResponseError
			if errors.As(err, &responseErr) {
				data, _ := responseErr.Response["data"].(map[string]any)
				logging.Debugf("join room by share code error data keys=%v", mapKeys(data))
			}
			return fmt.Errorf("join share room: %w", err)
		}
	case options.shareGuest:
		var guestSession *api.GuestSession
		var guestErr error
		if cfg.DeviceID != "" && cfg.ClientID != "" {
			guestSession, guestErr = client.CreateGuestContext(ctx)
		}
		if guestSession == nil {
			var identity *api.DeviceIdentity
			guestSession, identity, guestErr = client.CreateUnboundGuestContext(ctx, "guest-controller")
			if guestErr == nil && identity != nil {
				if err := saveUnboundIdentity(ctx, options.configPath, identity); err != nil {
					return fmt.Errorf("save unbound device identity: %w", err)
				}
			}
		}
		if guestErr != nil {
			return fmt.Errorf("create guest: %w", guestErr)
		}
		controllerGuestDeviceID = guestSession.DeviceID
		room, err = client.JoinRoomByShareCodeWithGuestContext(ctx, guestSession, options.shareID, options.shareCode)
		if err != nil {
			var responseErr *api.ResponseError
			if errors.As(err, &responseErr) && responseErr.Code == api.CodeObjectNotFound {
				// A server-side restriction, not a transient condition.
				return permanent(fmt.Errorf("join guest share room: %w; the API only exposes "+
					"shares to logged-in users, so the controlling side cannot join "+
					"with a guest identity: run %q on this machine and retry, the "+
					"served side can stay accountless", err, "uulink -login"))
			}
			return fmt.Errorf("join guest share room: %w", err)
		}
	case options.roomFile != "":
		room, err = loadRoomFile(options.roomFile)
		if err != nil {
			return fmt.Errorf("load room file: %w", err)
		}
		logging.Debugf("loaded room from %s", options.roomFile)
		// The room-file controller reuses the guest's signaling token. The
		// passive peer skips the controller-role events that the gateway
		// rejects for this token, while Controlling=true prevents the gateway
		// from treating the second connection as a duplicate controlled session.
		room.IsRoomFileController = true
	default:
		logging.Infof("joining remote device %s", targetDevID)
		room, err = client.JoinRoomByDeviceContext(ctx, targetDevID, false)
		if err != nil {
			return fmt.Errorf("join room: %w", err)
		}
	}
	recordStage("room_join")
	logging.Debugf("signaling server=%s gateways=%d", room.SignalingServer, len(room.SignalingList))
	if err := ctx.Err(); err != nil {
		return nil
	}

	// Step 2: connect to signaling gateway, falling back through the
	// candidates the room advertised.
	sig, err := connectSignaling(room, true, cfg)
	if err != nil {
		return fmt.Errorf("signaling connect: %w", err)
	}
	defer sig.Close()
	recordStage("signaling")
	if err := ctx.Err(); err != nil {
		return nil
	}

	// Log forward_setting events (server pushes these after answer)
	sig.On("forward_setting", func(ev *signaling.Event) {
		if len(ev.Args) > 0 {
			logging.Debugf("[signaling] forward_setting received (%d bytes)", len(ev.Args[0]))
		}
	})

	capability, err := hex.DecodeString(options.capability)
	if err != nil {
		return permanent(fmt.Errorf("cap override: %w", err))
	}
	if options.capability == "" {
		capability = nil
	}
	// Step 4: control handshake (gets client_id, ice_id, TURN servers)
	var tun *tunnel.Tunnel
	peerDeviceID := cfg.DeviceID
	if options.controlDeviceID != "" {
		peerDeviceID = options.controlDeviceID
		logging.Debugf("control ConnectOptions device_id=%s auth_device_id=%s", peerDeviceID, cfg.DeviceID)
	} else if controllerGuestDeviceID != "" {
		// A guest controller has its own ephemeral device identity. Keep it
		// separate from the logged-in config device used for API headers.
		peerDeviceID = controllerGuestDeviceID
		logging.Debugf("control ConnectOptions device_id=%s auth_device_id=%s", peerDeviceID, cfg.DeviceID)
	}
	var official *peer.OfficialChannels
	if options.official {
		official = peer.NewOfficialChannels(transportTimeout)
		official.SyncConnectType = supportsConnectTypeSync(ctx, client, options.deviceID)
	}
	expandSet := newSessionSet(ctx, cfg.Network.BondTCP && official == nil)
	defer expandSet.closeAll()
	p, err := peer.NewController(&peer.Config{
		Bond:          expandSet.bond,
		Official:      official,
		Capability:    capability,
		VersionName:   cfg.Identity().VersionName,
		Platform:      cfg.Identity().Platform,
		Network:       cfg.Network,
		Signal:        sig,
		DeviceID:      peerDeviceID,
		AppControlID:  controllerAppControlID,
		Passive:       room.IsRoomFileController,
		TransportMode: options.transportMode,
	})
	if err != nil {
		return fmt.Errorf("control handshake: %w", err)
	}
	defer p.Close()
	recordStage("control_handshake")

	// Step 6: start the local listener once the control channel is ready.
	// A relayed session is rate limited per TURN allocation, so the pool asks
	// the served side for additional rooms in band and joins them here. The
	// negotiator has to be in place before the peer reports its mode.
	negotiator := newExpandNegotiator()
	recoveryConfig := *cfg
	var pool *tunnel.SessionPool
	pool = tunnel.NewSessionPool(options.sessions.target,
		func(_ int) error {
			return maintainControllerPool(client, &recoveryConfig, negotiator, tun, pool, expandSet, options.sessions, options.transportMode, options.p2pTimeout, secPolicy)
		})
	tun, err = tunnel.NewTunnelWithSettings(rules, pool, cfg.Network)
	if err != nil {
		return err
	}
	tun.SetSecurityPolicy(secPolicy)
	if expandSet.bond != nil {
		tun.UseBond(expandSet.bond)
	}
	defer attachTelemetry(ctx, p, pool, tun)()
	tun.AddSession("primary", p)
	if official != nil {
		official.OnFrame(tun.UseOfficialMapping(official.SendFrame, true))
	} else {
		expandSet.bindControl = func(path *peer.Peer) {
			path.OnControlMessage(func(data []byte) { negotiator.handle(data) })
		}
		expandSet.bindControl(p)
	}
	p.OnModeChange(pool.OnModeDetected)
	runErr := make(chan error, 1)
	monitorPrimary(expandSet.ctx, p, runErr)
	tunnelReady := make(chan struct{})
	// The LAN announcer is started from the data-channel callback and stopped
	// from this goroutine, so guard it.
	var lanMu sync.Mutex
	var lanAnnouncer *landiscover.Service
	p.OnControlOpen(func() {
		if err := p.ValidateTransportMode(); err != nil {
			select {
			case runErr <- fmt.Errorf("validate transport: %w", err):
			default:
			}
			return
		}
		if len(rules) > 0 {
			if err := tun.Start(); err != nil {
				select {
				case runErr <- fmt.Errorf("start tunnel: %w", err):
				default:
				}
				return
			}
			logActiveMappings("port forwarding active", rules)
			if options.lanDiscovery {
				lanMu.Lock()
				if lanAnnouncer == nil {
					announcer, err := landiscover.Start(options.lanMotd, rules[0].LocalPort, 0)
					if err != nil {
						logging.Warnf("start LAN discovery: %v", err)
					}
					lanAnnouncer = announcer
				}
				lanMu.Unlock()
			}
		} else {
			logging.Infof("inbound port mapping active (no local listeners configured)")
		}
		logSecurityPolicy(secPolicy)
		close(tunnelReady)
	})
	defer tun.Stop()
	defer func() {
		lanMu.Lock()
		announcer := lanAnnouncer
		lanMu.Unlock()
		if announcer != nil {
			announcer.Stop()
		}
	}()

	if err := p.Connect(nil); err != nil {
		return fmt.Errorf("peer connect: %w", err)
	}

	logging.Infof("waiting for WebRTC connection")

	if options.mixKCP {
		startMixKCPProbe(p)
	}

	sig.On("bmsg_push", func(ev *signaling.Event) {
		if len(ev.Args) > 0 {
			logging.Debugf("[signaling] bmsg_push received (%d bytes)", len(ev.Args[0]))
		}
	})
	sig.On("peerConnected", func(ev *signaling.Event) {
		logging.Infof("peer connected")
	})
	sig.On("peerError", func(ev *signaling.Event) {
		if len(ev.Args) > 0 {
			logging.Errorf("peer error: %s", truncate(string(ev.Args[0]), 150))
		}
	})

	// A P2P attempt in auto mode is abandoned after p2pTimeout so the next
	// attempt can require a relay; zero disables that fallback.
	var p2pTimer <-chan time.Time
	if options.transportMode == peer.TransportAuto && options.p2pTimeout > 0 {
		p2pTimer = time.After(options.p2pTimeout)
	}
	readyTimeout := time.After(transportTimeout)
	transportReady := func() {
		recordStage("forwarding_ready")
		logging.Infof("transport connection ready (mode=%s)", p.SelectedPairMode())
		if options.onReady != nil {
			options.onReady()
		}
	}

	select {
	case <-tunnelReady:
		transportReady()
	case <-p2pTimer:
		state := p.ConnectionState()
		logging.Infof("[peer] %s countdown: peer connection state is %s", options.p2pTimeout, state)
		if state != "connected" {
			return fmt.Errorf("%w: peer connection state is %s after %s countdown", errP2PTimeout, state, options.p2pTimeout)
		}
		select {
		case <-tunnelReady:
			transportReady()
		case <-readyTimeout:
			return fmt.Errorf("transport connection timeout: connection not ready within %s", transportTimeout)
		case <-ctx.Done():
			logging.Infof("interrupted, shutting down")
			return nil
		case <-sig.Done():
			return errSignalingClosed
		case <-sig.NamespaceDisconnected():
			return fmt.Errorf("signaling namespace disconnected: %w", errSignalingClosed)
		case err := <-runErr:
			return err
		}
	case <-readyTimeout:
		return fmt.Errorf("transport connection timeout: connection not ready within %s", transportTimeout)
	case <-ctx.Done():
		logging.Infof("interrupted, shutting down")
		return nil
	case <-sig.Done():
		return errSignalingClosed
	case <-sig.NamespaceDisconnected():
		return fmt.Errorf("signaling namespace disconnected: %w", errSignalingClosed)
	case err := <-runErr:
		return err
	}

	select {
	case <-ctx.Done():
		logging.Infof("interrupted, shutting down")
		return nil
	case <-sig.Done():
		err = errSignalingClosed
	case err = <-runErr:
	}
	return survivePrimaryLoss(ctx, pool, func() {
		_ = p.Close()
		_ = sig.Close()
	}, err)
}

// supportsConnectTypeSync follows the official ability table, where Windows and
// macOS clients accept connect_type_sync from version 4.54.0.
func supportsConnectTypeSync(ctx context.Context, client *api.Client, deviceID string) bool {
	devices, err := client.GetDeviceListContext(ctx)
	if err != nil {
		logging.Debugf("device list for connect_type_sync: %v", err)
		return false
	}
	for _, device := range devices {
		if device.DeviceID == deviceID {
			return acceptsConnectTypeSync(device)
		}
	}
	return false
}

func acceptsConnectTypeSync(device api.DeviceInfo) bool {
	if device.Platform != auth.WindowsPlatform && device.Platform != auth.MacPlatform {
		return false
	}
	var major, minor int
	if _, err := fmt.Sscanf(device.VersionName, "%d.%d", &major, &minor); err != nil {
		return false
	}
	return major > 4 || major == 4 && minor >= 54
}
