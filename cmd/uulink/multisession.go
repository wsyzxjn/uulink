package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wsyzxjn/uulink/pkg/api"
	"github.com/wsyzxjn/uulink/pkg/auth"
	"github.com/wsyzxjn/uulink/pkg/logging"
	"github.com/wsyzxjn/uulink/pkg/peer"
	"github.com/wsyzxjn/uulink/pkg/settings"
	"github.com/wsyzxjn/uulink/pkg/signaling"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

// Multi-session relay pooling: a single TURN allocation is rate limited, so a
// pooled deployment runs one controlled guest room per session and the
// controller joins every share. Streams are pinned to one session each and
// the tunnel state is shared, so ordering within a stream is preserved.

const (
	defaultAutoSessions = 4
	maxRelaySessions    = settings.HardSessionLimit
)

// sessionPolicy describes whether the relay pool should grow automatically or
// stay at a caller-selected fixed size.
type sessionPolicy struct {
	mode   string
	target int
	auto   bool
}

func (s sessionPolicy) forOfficialPeer(rules []tunnel.Rule) (sessionPolicy, error) {
	if !s.auto && s.target > 1 {
		return sessionPolicy{}, usageErrorf("official port mapping requires a single session")
	}
	for _, rule := range rules {
		if rule.Protocol == "udp" || rule.SessionSlot > 1 {
			return sessionPolicy{}, usageErrorf("official port mapping accepts TCP mappings on session 1")
		}
	}
	return sessionPolicy{mode: "manual", target: 1}, nil
}

// resolveSessionPolicy keeps the historical manual behavior while making the
// default adaptive. An explicit -sessions value always wins. Otherwise
// session_mode selects auto/manual; a legacy config with only sessions=N uses
// that value as the auto-mode cap.
func resolveSessionPolicy(flagValue, configMode string, configSessions, limit int) (sessionPolicy, error) {
	if limit == 0 {
		limit = settings.DefaultSessionLimit
	}
	if limit < 1 || limit > maxRelaySessions {
		return sessionPolicy{}, fmt.Errorf("invalid session limit %d", limit)
	}
	flagValue = strings.ToLower(strings.TrimSpace(flagValue))
	configMode = strings.ToLower(strings.TrimSpace(configMode))

	if flagValue != "" {
		if flagValue == "auto" {
			return autoSessionPolicy(0, limit)
		}
		target, err := parseSessionTarget(flagValue, limit)
		if err != nil {
			return sessionPolicy{}, err
		}
		return sessionPolicy{mode: "manual", target: target}, nil
	}

	switch configMode {
	case "":
		return autoSessionPolicy(0, limit)
	case "auto":
		return autoSessionPolicy(configSessions, limit)
	case "manual":
		target := configSessions
		if target == 0 {
			target = 1
		}
		if target < 1 || target > limit {
			return sessionPolicy{}, fmt.Errorf("sessions must be between 1 and %d", limit)
		}
		return sessionPolicy{mode: "manual", target: target}, nil
	default:
		return sessionPolicy{}, fmt.Errorf("invalid session_mode %q: use auto or manual", configMode)
	}
}

func autoSessionPolicy(configSessions, limit int) (sessionPolicy, error) {
	target := configSessions
	if target == 0 {
		target = min(defaultAutoSessions, limit)
	}
	if target < 1 || target > limit {
		return sessionPolicy{}, fmt.Errorf("sessions must be between 1 and %d", limit)
	}
	return sessionPolicy{mode: "auto", target: target, auto: true}, nil
}

func parseSessionTarget(value string, limit int) (int, error) {
	target, err := strconv.Atoi(value)
	if err != nil || target < 1 {
		return 0, fmt.Errorf("invalid sessions value %q: use auto or an integer from 1 to %d", value, limit)
	}
	if target < 1 || target > limit {
		return 0, fmt.Errorf("sessions must be between 1 and %d", limit)
	}
	return target, nil
}

type shareEntry struct {
	ID   string
	Code string
}

// multiSessionShares returns more than one share only when the controller was
// given several shares: comma-separated -share-id/-share-code values or a
// multi-share room file written by the pooled guest server.
func multiSessionShares(roomFile string, shareJoin, shareGuest bool, shareID, shareCode string) ([]shareEntry, error) {
	if roomFile != "" && (shareJoin || shareGuest) {
		shares, err := loadGuestShareFile(roomFile)
		if err != nil {
			return nil, fmt.Errorf("load guest share file: %w", err)
		}
		entries := make([]shareEntry, 0, len(shares))
		for _, share := range shares {
			entries = append(entries, shareEntry{ID: share.ConnectID, Code: share.ConnectCode})
		}
		return entries, nil
	}
	if !strings.Contains(shareID, ",") {
		return nil, nil
	}
	ids := strings.Split(shareID, ",")
	codes := strings.Split(shareCode, ",")
	if len(ids) != len(codes) {
		return nil, fmt.Errorf("mismatched number of share IDs (%d) and share codes (%d)", len(ids), len(codes))
	}
	entries := make([]shareEntry, 0, len(ids))
	for i := range ids {
		id := strings.TrimSpace(ids[i])
		code := strings.TrimSpace(codes[i])
		if id == "" || code == "" {
			return nil, fmt.Errorf("share entry %d has an empty ID or code", i+1)
		}
		entries = append(entries, shareEntry{ID: id, Code: code})
	}
	return entries, nil
}

type multiSessionControllerOptions struct {
	transportMode peer.TransportMode
	onReady       func()
	useGuest      bool
	// p2pTimeout bounds each session's direct connection attempt in auto
	// mode; zero disables the relay fallback.
	p2pTimeout time.Duration
}

// sessionRuntime owns the signaling connection and peer of one pooled session.
type sessionRuntime struct {
	id      string
	sig     *signaling.Client
	peer    *peer.Peer
	once    sync.Once
	mu      sync.Mutex
	closed  bool
	done    chan struct{}
	cleanup func()
}

func (s *sessionRuntime) close() {
	s.once.Do(func() {
		s.mu.Lock()
		s.closed = true
		if s.cleanup != nil {
			s.cleanup()
		}
		s.mu.Unlock()
		if s.peer != nil {
			_ = s.peer.Close()
		}
		if s.sig != nil {
			_ = s.sig.Close()
		}
		if s.done != nil {
			close(s.done)
		}
	})
}

// activate serializes readiness callbacks with teardown.
func (s *sessionRuntime) activate(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		fn()
	}
}

// sessionSet owns pooled sessions and reports failures that require shutting
// down the whole pool. Individual transport failures are repaired per slot.
type sessionSet struct {
	mu          sync.Mutex
	sessions    []*sessionRuntime
	failed      chan error
	onReady     func()
	bindControl func(*peer.Peer)
	bond        *peer.Bond
	once        sync.Once
	closed      bool
	ctx         context.Context
	cancel      context.CancelFunc
	jobs        sync.WaitGroup
}

func newSessionSet(parent context.Context, bond bool) *sessionSet {
	ctx, cancel := context.WithCancel(parent)
	set := &sessionSet{failed: make(chan error, 1), ctx: ctx, cancel: cancel}
	if bond {
		set.bond = peer.NewBond(ctx)
	}
	return set
}

func (s *sessionSet) begin() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.jobs.Add(1)
	return true
}

func (s *sessionSet) add(rt *sessionRuntime) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		rt.close()
		return
	}
	select {
	case <-rt.done:
		s.mu.Unlock()
		return
	default:
	}
	s.sessions = append(s.sessions, rt)
	s.mu.Unlock()
}

func (s *sessionSet) remove(id string) {
	s.mu.Lock()
	var removed *sessionRuntime
	kept := s.sessions[:0]
	for _, rt := range s.sessions {
		if rt.id == id {
			removed = rt
		} else {
			kept = append(kept, rt)
		}
	}
	s.sessions = kept
	s.mu.Unlock()
	if removed != nil {
		removed.close()
	}
}

func (s *sessionSet) fail(err error) {
	select {
	case s.failed <- err:
	default:
	}
}

func (s *sessionSet) closeAll() {
	s.mu.Lock()
	sessions := append([]*sessionRuntime(nil), s.sessions...)
	s.sessions = nil
	s.closed = true
	s.cancel()
	s.mu.Unlock()
	for _, rt := range sessions {
		rt.close()
	}
	s.jobs.Wait()
}

// startTunnelOnce starts the shared tunnel when the first session is ready.
func (s *sessionSet) startTunnelOnce(tun *tunnel.Tunnel, rules []tunnel.Rule, policy tunnel.SecurityPolicy, label string) {
	s.once.Do(func() {
		if len(rules) > 0 {
			if err := tun.Start(); err != nil {
				s.fail(fmt.Errorf("start tunnel: %w", err))
				return
			}
			logActiveMappings(label, rules)
		} else {
			logging.Infof("inbound port mapping active (no local listeners configured)")
		}
		logSecurityPolicy(policy)
		if s.onReady != nil {
			s.onReady()
		}
	})
}

func (s *sessionSet) waitForShutdown(ctx context.Context) error {
	select {
	case <-ctx.Done():
		logging.Infof("interrupted, shutting down")
		return nil
	case err := <-s.failed:
		return err
	}
}

func connectSignaling(room *api.RoomConnectionInfo, controlling bool, cfg *auth.Config) (*signaling.Client, error) {
	network, err := cfg.Network.Resolve()
	if err != nil {
		return nil, err
	}
	var candidates []string
	if room.SignalingServer != "" {
		candidates = append(candidates, room.SignalingServer)
	}
	for _, g := range room.SignalingList {
		if g != "" && g != room.SignalingServer {
			candidates = append(candidates, g)
		}
	}
	if len(candidates) == 0 {
		return nil, errors.New("no signaling gateways provided in room info")
	}

	var lastErr error
	for _, gateway := range candidates {
		sig, err := signaling.Connect(&signaling.ConnectConfig{
			GatewayURL:  gateway,
			Version:     cfg.Identity().StreamerVersion,
			UserAgent:   cfg.Identity().WebSocketUserAgent,
			Network:     cfg.Network,
			NRDAuth:     room.Token,
			Controlling: controlling,
		})
		if err != nil {
			lastErr = fmt.Errorf("gateway %s: %w", gateway, err)
			continue
		}
		select {
		case <-sig.NamespaceConnected():
			return sig, nil
		case <-time.After(time.Duration(network.SignalingTimeoutSeconds) * time.Second):
			sig.Close()
			lastErr = fmt.Errorf("gateway %s: namespace connect timeout", gateway)
			continue
		case <-sig.Done():
			lastErr = fmt.Errorf("gateway %s: closed before namespace connection", gateway)
			continue
		}
	}
	return nil, fmt.Errorf("all signaling gateways failed (last error: %w)", lastErr)
}

// doMultiSessionController joins one share per pooled session and forwards the
// configured rules across all of them.
func doMultiSessionController(ctx context.Context, client *api.Client, cfg *auth.Config, rules []tunnel.Rule, shares []shareEntry, options multiSessionControllerOptions, secPolicy tunnel.SecurityPolicy) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	if len(shares) > cfg.Network.SessionLimit {
		return permanent(fmt.Errorf("share count exceeds network.session_limit"))
	}
	logging.Infof("starting multi-session controller with %d sessions", len(shares))
	pool := tunnel.NewSessionPool(len(shares), nil)
	tun, err := tunnel.NewTunnelWithSettings(rules, pool, cfg.Network)
	if err != nil {
		return err
	}
	tun.SetSecurityPolicy(secPolicy)
	defer tun.Stop()

	set := newSessionSet(ctx, cfg.Network.BondTCP)
	if set.bond != nil {
		tun.UseBond(set.bond)
	}
	defer attachTelemetry(ctx, nil, pool, tun)()
	set.onReady = options.onReady
	defer set.closeAll()

	// Every session requires relay when the controller asked for it; the
	// server side cannot request relay for a pooled guest room.
	useGuest := options.useGuest || cfg.JWT == ""
	var guestConfigs []auth.Config
	if useGuest {
		guestConfigs = make([]auth.Config, len(shares))
		for index := range shares {
			guestConfigs[index] = *cfg
			if index > 0 {
				guestConfigs[index].UnboundClientID = ""
				guestConfigs[index].UnboundDeviceID = ""
				guestConfigs[index].UnboundPlatform = 0
			}
		}
	}
	set.startShareSlots(shares, func(ctx context.Context, index int, entry shareEntry) (*sessionRuntime, error) {
		client, cfg := client, cfg
		if useGuest {
			cfg = &guestConfigs[index]
			client = api.NewClient(cfg)
		}
		sessionID := fmt.Sprintf("session-%d", index+1)
		id := nextSessionID(sessionID)
		rt, err := startPooledController(ctx, client, cfg, tun, pool, set, id, entry, useGuest, options.transportMode, options.p2pTimeout, rules, secPolicy)
		if errors.Is(err, errP2PTimeout) && options.transportMode == peer.TransportAuto {
			logging.Infof("[multisession] %s: P2P timed out, retrying with relay transport", id)
			rt, err = startPooledController(ctx, client, cfg, tun, pool, set, nextSessionID(sessionID), entry, useGuest, peer.TransportRelay, options.p2pTimeout, rules, secPolicy)
		}
		return rt, err
	})

	logging.Infof("waiting for WebRTC connections")
	return set.waitForShutdown(ctx)
}

func (s *sessionSet) startShareSlots(shares []shareEntry, start func(context.Context, int, shareEntry) (*sessionRuntime, error)) {
	var remaining atomic.Int32
	remaining.Store(int32(len(shares)))
	for index, entry := range shares {
		s.maintainSession(nil, func(ctx context.Context) (*sessionRuntime, error) {
			rt, err := start(ctx, index, entry)
			if err != nil {
				return nil, fmt.Errorf("session-%d: %w", index+1, err)
			}
			return rt, nil
		}, func(err error) {
			logging.Warnf("[pool] cannot join: %v", err)
			if remaining.Add(-1) == 0 {
				s.fail(fmt.Errorf("all share slots failed permanently: %w", err))
			}
		})
	}
}

func startPooledController(ctx context.Context, client *api.Client, cfg *auth.Config, tun *tunnel.Tunnel, pool *tunnel.SessionPool, set *sessionSet, sessionID string, entry shareEntry, useGuest bool, transportMode peer.TransportMode, p2pTimeout time.Duration, rules []tunnel.Rule, secPolicy tunnel.SecurityPolicy) (*sessionRuntime, error) {
	var room *api.RoomConnectionInfo
	peerDeviceID := cfg.DeviceID
	if useGuest {
		guestSession, _, err := client.CreateUnboundGuestContext(ctx, fmt.Sprintf("guest-ctrl-%s", sessionID))
		if err != nil {
			return nil, fmt.Errorf("create guest: %w", err)
		}
		// A guest controller has its own ephemeral device identity.
		peerDeviceID = guestSession.DeviceID
		room, err = client.JoinRoomByShareCodeWithGuestContext(ctx, guestSession, entry.ID, entry.Code)
		if err != nil {
			return nil, fmt.Errorf("join guest share room: %w", err)
		}
	} else {
		var err error
		room, err = client.JoinRoomByShareCodeContext(ctx, entry.ID, entry.Code)
		if err != nil {
			return nil, fmt.Errorf("join share room: %w", err)
		}
	}

	sig, err := connectSignaling(room, true, cfg)
	if err != nil {
		return nil, err
	}
	rt := &sessionRuntime{id: sessionID, sig: sig, done: make(chan struct{})}
	// Cleanup is installed before readiness can race with a timeout.
	rt.cleanup = func() { pool.RemoveSession(sessionID) }

	p, err := peer.NewController(&peer.Config{
		Bond:          set.bond,
		VersionName:   cfg.Identity().VersionName,
		Platform:      cfg.Identity().Platform,
		Network:       cfg.Network,
		Signal:        sig,
		DeviceID:      peerDeviceID,
		TransportMode: transportMode,
	})
	if err != nil {
		rt.close()
		return nil, fmt.Errorf("control handshake: %w", err)
	}
	rt.peer = p
	if set.bindControl != nil {
		set.bindControl(p)
	}
	if err := p.Connect(nil); err != nil {
		rt.close()
		return nil, fmt.Errorf("peer connect: %w", err)
	}

	ready := make(chan error, 1)
	p.OnControlOpen(func() {
		if err := p.ValidateTransportMode(); err != nil {
			select {
			case ready <- fmt.Errorf("%s: validate transport: %w", sessionID, err):
			default:
			}
			return
		}
		rt.activate(func() { tun.AddSession(sessionID, p) })
		select {
		case ready <- nil:
		default:
		}
		logging.Infof("[pool] controller %s ready (sessions in pool: %d)", sessionID, pool.SessionCount())
		set.startTunnelOnce(tun, rules, secPolicy, "multi-session port forwarding active")
	})
	var p2pTimer <-chan time.Time
	if transportMode == peer.TransportAuto && p2pTimeout > 0 {
		p2pTimer = time.After(p2pTimeout)
	}

	select {
	case err := <-ready:
		if err == nil {
			monitorSession(set, rt)
			return rt, nil
		}
		rt.close()
		return nil, err
	case <-p2pTimer:
		state := p.ConnectionState()
		logging.Infof("[peer] %s: %s countdown: peer connection state is %s", sessionID, p2pTimeout, state)
		if state != "connected" {
			rt.close()
			return nil, fmt.Errorf("%w: %s peer connection state is %s after %s countdown", errP2PTimeout, sessionID, state, p2pTimeout)
		}
		select {
		case err := <-ready:
			if err == nil {
				monitorSession(set, rt)
				return rt, nil
			}
			rt.close()
			return nil, err
		case <-set.ctx.Done():
			rt.close()
			return nil, set.ctx.Err()
		case <-sig.Done():
			rt.close()
			return nil, fmt.Errorf("%s: signaling closed before data channel ready", sessionID)
		case <-time.After(time.Duration(cfg.Network.TransportTimeoutSeconds) * time.Second):
			rt.close()
			return nil, fmt.Errorf("%s: data channel readiness timeout", sessionID)
		}
	case <-set.ctx.Done():
		rt.close()
		return nil, set.ctx.Err()
	case <-sig.Done():
		rt.close()
		return nil, fmt.Errorf("%s: signaling closed before data channel ready", sessionID)
	case <-time.After(time.Duration(cfg.Network.TransportTimeoutSeconds) * time.Second):
		rt.close()
		return nil, fmt.Errorf("%s: data channel readiness timeout", sessionID)
	}
}

// doMultiSessionUnboundGuestServe creates one unbound guest room per session
// and serves the configured rules through the pooled sessions.
func doMultiSessionUnboundGuestServe(ctx context.Context, cfg *auth.Config, rules []tunnel.Rule, roomFile string, shareOptions guestShareOptions, policy tunnel.SecurityPolicy, targetSessions int, onReady func()) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	if targetSessions > cfg.Network.SessionLimit {
		return permanent(fmt.Errorf("session count exceeds network.session_limit"))
	}
	hostname, err := cfg.EffectiveHostname()
	if err != nil {
		return fmt.Errorf("resolve hostname: %w", err)
	}
	logging.Infof("initializing %d unbound guest sessions for the relay pool", targetSessions)

	pool := tunnel.NewSessionPool(targetSessions, nil)
	tun, err := tunnel.NewTunnelWithSettings(rules, pool, cfg.Network)
	if err != nil {
		return err
	}
	tun.SetSecurityPolicy(policy)
	defer tun.Stop()

	set := newSessionSet(ctx, cfg.Network.BondTCP)
	if set.bond != nil {
		tun.UseBond(set.bond)
	}
	defer attachTelemetry(ctx, nil, pool, tun)()
	set.onReady = onReady
	defer set.closeAll()
	shares := make([]*api.GuestShareInfo, targetSessions)
	configs := make([]auth.Config, targetSessions)
	runtimes := make([]*sessionRuntime, targetSessions)
	for index := range targetSessions {
		if ctx.Err() != nil {
			return nil
		}
		sessionID := fmt.Sprintf("session-%d", index+1)
		configs[index] = *cfg
		sessionCfg := &configs[index]
		if index > 0 {
			sessionCfg.UnboundClientID = ""
			sessionCfg.UnboundDeviceID = ""
			sessionCfg.UnboundPlatform = 0
		}
		rt, share, err := startPooledGuestServer(ctx, api.NewClient(sessionCfg), sessionCfg, tun, pool, set, sessionID, fmt.Sprintf("%s-%d", hostname, index+1), shareOptions, rules, policy)
		if err != nil {
			return fmt.Errorf("%s: %w", sessionID, err)
		}
		set.add(rt)
		runtimes[index] = rt
		shares[index] = share
	}

	publish := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if roomFile != "" {
			if err := saveMultiGuestShareFile(roomFile, shares); err != nil {
				return permanent(fmt.Errorf("save multi guest share file: %w", err))
			}
		}
		ids := make([]string, 0, len(shares))
		codes := make([]string, 0, len(shares))
		for _, share := range shares {
			ids = append(ids, share.ConnectID)
			codes = append(codes, share.ConnectCode)
		}
		logging.Infof("multi-session guest shares ready (%d sessions): uulink share join -id %s -code %s",
			len(shares), strings.Join(ids, ","), strings.Join(codes, ","))
		return nil
	}
	if err := publish(); err != nil {
		return err
	}
	var shareMu sync.Mutex
	for index, rt := range runtimes {
		set.maintainSession(rt, func(ctx context.Context) (*sessionRuntime, error) {
			sessionCfg := &configs[index]
			rt, share, err := startPooledGuestServer(ctx, api.NewClient(sessionCfg), sessionCfg, tun, pool, set, nextSessionID(fmt.Sprintf("session-%d", index+1)), fmt.Sprintf("%s-%d", hostname, index+1), shareOptions, rules, policy)
			if err != nil {
				return nil, err
			}
			shareMu.Lock()
			shares[index] = share
			err = publish()
			shareMu.Unlock()
			if err != nil {
				rt.close()
				return nil, err
			}
			return rt, nil
		}, set.fail)
	}

	return set.waitForShutdown(ctx)
}

func startPooledGuestServer(ctx context.Context, client *api.Client, cfg *auth.Config, tun *tunnel.Tunnel, pool *tunnel.SessionPool, set *sessionSet, sessionID, hostname string, shareOptions guestShareOptions, rules []tunnel.Rule, policy tunnel.SecurityPolicy) (*sessionRuntime, *api.GuestShareInfo, error) {
	guestSession, _, err := client.CreateUnboundGuestContext(ctx, hostname)
	if err != nil {
		return nil, nil, fmt.Errorf("create unbound guest: %w", err)
	}
	// The guest session carries its own client/device identity, so the shared
	// client signs every request for this session with the right headers.
	room, err := client.CreateGuestRoomContext(ctx, guestSession)
	if err != nil {
		return nil, nil, fmt.Errorf("create guest room: %w", err)
	}

	sig, err := connectSignaling(room, false, cfg)
	if err != nil {
		return nil, nil, err
	}
	rt := &sessionRuntime{id: sessionID, sig: sig, done: make(chan struct{})}
	ctx, cancel := context.WithCancel(ctx)
	rt.cleanup = func() {
		cancel()
		pool.RemoveSession(sessionID)
	}
	share, err := prepareGuestShare(ctx, client, guestSession, shareOptions)
	if err != nil {
		rt.close()
		return nil, nil, err
	}

	// currentShare is only touched by the push worker, in arrival order.
	currentShare := share
	pushes := newPushQueue(sig.Done())
	sig.On("bmsg_push", func(ev *signaling.Event) {
		if len(ev.Args) == 0 {
			return
		}
		var push struct {
			Type string `json:"type"`
			Data struct {
				ControlID string `json:"control_id"`
				Salt      string `json:"salt"`
			} `json:"data"`
		}
		if err := json.Unmarshal(ev.Args[0], &push); err != nil {
			logging.Errorf("[%s] controlled bmsg_push parse error: %v", sessionID, err)
			return
		}
		if push.Data.ControlID == "" {
			logging.Debugf("[%s] controlled bmsg_push type=%q without control_id", sessionID, push.Type)
			return
		}
		// Several API round trips follow; the queue keeps them off the
		// signaling read loop and in arrival order.
		if err := pushes.submit(pushQueueKey(push.Type, push.Data.ControlID), func() {
			handlePooledPush(ctx, client, guestSession, sessionID, push.Type, push.Data.ControlID, push.Data.Salt, &currentShare, shareOptions)
		}); err != nil {
			logging.Warnf("[%s] bmsg_push queue rejected: type=%q control_id_len=%d err=%v", sessionID, push.Type, len(push.Data.ControlID), err)
		}
	})

	p, err := peer.NewControlled(&peer.Config{
		Bond:    set.bond,
		Network: cfg.Network,
		Signal:  sig,
	})
	if err != nil {
		rt.close()
		return nil, nil, fmt.Errorf("create controlled peer: %w", err)
	}
	rt.peer = p
	if set.bindControl != nil {
		set.bindControl(p)
	}
	p.OnControlOpen(func() {
		rt.activate(func() { tun.AddSession(sessionID, p) })
		logging.Infof("[pool] controlled %s ready (sessions in pool: %d)", sessionID, pool.SessionCount())
		set.startTunnelOnce(tun, rules, policy, "multi-session reverse port forwarding active")
	})

	if room.ReportURL != "" && room.ReportToken != "" {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if _, err := client.ReportIPContext(ctx, room); err != nil {
			logging.Debugf("[%s] report relay IP: %v", sessionID, err)
		}
		if _, err := client.ReportEchoServersContext(ctx, room); err != nil {
			logging.Debugf("[%s] report relay echo servers: %v", sessionID, err)
		}
	}
	monitorSession(set, rt)
	return rt, share, nil
}

func handlePooledPush(ctx context.Context, client *api.Client, guestSession *api.GuestSession, sessionID, pushType, controlID, salt string, currentShare **api.GuestShareInfo, shareOptions guestShareOptions) {
	switch pushType {
	case "remote_control":
		updatedShare, err := uploadGuestShareCode(ctx, client, guestSession, *currentShare, controlID, salt, shareOptions)
		if err != nil {
			logging.Errorf("[%s] upload remote-control guest share sign failed: %v", sessionID, err)
			return
		}
		*currentShare = updatedShare
		if _, err := client.GuestShareConfirmationContext(ctx, guestSession, &api.GuestShareConfirmationRequest{
			ControlID:    controlID,
			AllowControl: true,
			NeedPassword: shareOptions.AuthMode != api.ShareAuthCustom,
		}); err != nil {
			logging.Errorf("[%s] confirm remote control failed: %v", sessionID, err)
			return
		}
		logging.Infof("[%s] remote control confirmed", sessionID)
	case "get_control_mode":
		updatedShare, err := uploadGuestShareCode(ctx, client, guestSession, *currentShare, controlID, salt, shareOptions)
		if err != nil {
			logging.Errorf("[%s] upload pushed guest share sign failed: %v", sessionID, err)
			return
		}
		*currentShare = updatedShare
		if _, err := client.GuestShareUploadControlModeContext(ctx, guestSession,
			api.NewGuestShareUploadControlModeRequest(controlID, true, shareOptions.AuthMode)); err != nil {
			logging.Errorf("[%s] upload pushed control mode failed: %v", sessionID, err)
		}
	default:
		logging.Debugf("[%s] controlled bmsg_push type=%q", sessionID, pushType)
	}
}

func saveMultiGuestShareFile(path string, shares []*api.GuestShareInfo) error {
	infos := make([]guestShareFileInfo, len(shares))
	for i, share := range shares {
		infos[i] = guestShareFileInfo{
			ConnectID:     share.ConnectID,
			ConnectCode:   share.ConnectCode,
			TemporaryCode: share.TemporaryCode,
			CustomCode:    share.CustomCode,
			ControlID:     share.ControlID,
		}
	}
	return auth.SaveJSONFile(path, infos)
}

// loadGuestShareFile reads either the multi-share array written by the pooled
// guest server or the single object written by serveRoom.
func loadGuestShareFile(path string) ([]*api.GuestShareInfo, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var infos []guestShareFileInfo
	if err := json.Unmarshal(data, &infos); err != nil {
		var single guestShareFileInfo
		if err := json.Unmarshal(data, &single); err != nil {
			return nil, fmt.Errorf("parse guest share file %s: %w", path, err)
		}
		infos = []guestShareFileInfo{single}
	}
	if len(infos) == 0 {
		return nil, errors.New("guest share file is empty")
	}
	shares := make([]*api.GuestShareInfo, 0, len(infos))
	for _, info := range infos {
		if info.ConnectID == "" {
			return nil, errors.New("guest share file entry has no connect_id")
		}
		if info.ConnectCode == "" {
			return nil, errors.New("guest share file entry has no connect_code")
		}
		shares = append(shares, &api.GuestShareInfo{
			ConnectID:     info.ConnectID,
			ConnectCode:   info.ConnectCode,
			TemporaryCode: info.TemporaryCode,
			CustomCode:    info.CustomCode,
			ControlID:     info.ControlID,
		})
	}
	return shares, nil
}
