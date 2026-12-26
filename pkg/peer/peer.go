// Package peer manages the WebRTC peer connection for UU Remote.
//
// Controller flow (reverse-engineered from official client):
//  1. socket.io connect (done by signaling.Client)
//  2. emit "control" event with GvPb_ConnectOptions protobuf attachment
//     -> server ACK returns client_id, ice_id, iceServers (STUN/TURN + credentials)
//  3. create PeerConnection with those ICE servers + data channels
//  4. emit "soac" offer with gzip(SDP) binary attachment
//  5. emit "soac" candidate events during ICE gathering
//  6. receive "soac" answer (gzip attachment) + candidates
package peer

import (
	"bytes"
	"compress/gzip"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/pion/datachannel"
	"github.com/pion/transport/v4"
	"github.com/pion/transport/v4/stdnet"
	"github.com/pion/webrtc/v4"
	"github.com/wsyzxjn/uulink/pkg/auth"
	"github.com/wsyzxjn/uulink/pkg/logging"
	"github.com/wsyzxjn/uulink/pkg/proto/gvpb"
	"github.com/wsyzxjn/uulink/pkg/settings"
	"github.com/wsyzxjn/uulink/pkg/signaling"
)

// Signaling control ACK error codes mapped from UU Remote's libstreamer.
const (
	CodeControlSelf                = 100001
	CodeControlAcquireLock         = 100002
	CodeAlreadyControlled          = 900001
	CodeControlDisconnected        = 900002
	CodeControlModifiedCount       = 900003
	CodeControlAuthorizeDenied     = 900004
	CodeMultiChannelDenied         = 900005
	CodeInternationalConnectDenied = 900006
)

// ControlErrorReason returns the official libstreamer reason label for a known
// signaling control ACK error code, or empty string if the code is unknown.
func ControlErrorReason(code int) string {
	switch code {
	case CodeControlSelf:
		return "control self"
	case CodeControlAcquireLock:
		return "control acquire lock"
	case CodeAlreadyControlled:
		return "already controlled"
	case CodeControlDisconnected:
		return "control disconnected"
	case CodeControlModifiedCount:
		return "control modified count"
	case CodeControlAuthorizeDenied:
		return "control authorize denied"
	case CodeMultiChannelDenied:
		return "multi channel denied"
	case CodeInternationalConnectDenied:
		return "international connect denied"
	default:
		return ""
	}
}

// ControlError is returned when the signaling gateway rejects a control
// handshake with a non-zero ACK code.
type ControlError struct {
	Code    int
	Message string
}

// Reason returns the mapped reason label for the error code, if known.
func (e *ControlError) Reason() string {
	return ControlErrorReason(e.Code)
}

func (e *ControlError) Error() string {
	reason := e.Reason()
	msg := strings.TrimSpace(e.Message)
	switch {
	case reason != "" && msg != "" && msg != reason:
		return fmt.Sprintf("control rejected, code %d (%s): %s", e.Code, reason, msg)
	case reason != "":
		return fmt.Sprintf("control rejected, code %d (%s)", e.Code, reason)
	case msg != "":
		return fmt.Sprintf("control rejected, code %d: %s", e.Code, msg)
	default:
		return fmt.Sprintf("control rejected, code %d", e.Code)
	}
}

// ControlAckData is the server's response to the control event.
type ControlAckData struct {
	Code       int    `json:"code"`
	Msg        string `json:"msg,omitempty"`
	ClientID   string `json:"client_id"`
	IceID      string `json:"ice_id"`
	ForceRelay bool   `json:"force_relay"`
	ICEServers []struct {
		URLs       string `json:"urls"`
		Username   string `json:"username,omitempty"`
		Credential string `json:"credential,omitempty"`
	} `json:"iceServers"`
}

// WebRTCICEServers converts the ack's iceServers to pion format.
func (a *ControlAckData) WebRTCICEServers() []webrtc.ICEServer {
	var out []webrtc.ICEServer
	for _, s := range a.ICEServers {
		out = append(out, webrtc.ICEServer{
			URLs:       []string{s.URLs},
			Username:   s.Username,
			Credential: s.Credential,
		})
	}
	return out
}

// Config for creating a controller Peer.
type Config struct {
	Bond          *Bond
	Official      *OfficialChannels
	Platform      int
	Capability    []byte
	Network       settings.Network
	Signal        *signaling.Client
	DeviceID      string // our device id (for streamer_data)
	VersionName   string // optional client version name override for ConnectOptions field 12
	AppControlID  string
	Passive       bool          // skip signaling control handshake (room-file controller)
	TransportMode TransportMode // controller transport policy: auto or relay
	// SDPOfferFile, when non-empty, makes the controller write its WebRTC
	// offer to this file and wait for SDPAnswerFile instead of using soac.
	SDPOfferFile  string
	SDPAnswerFile string
}

// Peer manages the UU Remote WebRTC session as controller.
type Peer struct {
	official               *OfficialChannels
	capability             []byte
	network                settings.Network
	sig                    *signaling.Client
	appControlID           string
	iceID                  string
	clientID               string
	routingClientID        string
	ack                    *ControlAckData
	sdpOfferFile           string
	sdpAnswerFile          string
	transportMode          TransportMode
	versionName            string
	effectiveTransportMode TransportMode
	pc                     *webrtc.PeerConnection
	quicCert               *tls.Certificate
	quic                   quicTCP
	bond                   *Bond
	bondLink               *bondLink
	roaming                bool
	control                datachannel.ReadWriteCloserDeadliner
	controlReady           chan struct{}
	transportStarted       time.Time
	iceSelected            time.Time
	dtlsConnected          time.Time
	controlHandler         func([]byte)
	controlHandlerReady    chan struct{}
	tcpHandler             func(datachannel.ReadWriteCloserDeadliner)
	tcpHandlerReady        chan struct{}
	udpHandler             func(string, datachannel.ReadWriteCloserDeadliner)
	udpHandlerReady        chan struct{}
	mu                     sync.Mutex
	onICEConnected         func()
	onModeChange           func(string)
	remoteCandidates       []string
	ackCh                  chan *ControlAckData
	soacMu                 sync.Mutex
	controlledReady        chan struct{}
	pendingSOAC            []*signaling.Event
	// Gateway STUN metadata belongs to this room/connection only. Both fields
	// are protected by soacMu and are never persisted into user configuration.
	controlledInfo    *signaling.ControlledInfo
	roomSTUNServers   []string
	remoteDescSet     bool
	pendingCandidates []webrtc.ICECandidateInit
	selectedPair      *webrtc.ICECandidatePair
	statsDone         chan struct{}
	statsRunning      bool
	pathProbe         PathProbeStats
	probeMisses       uint16
	restartRequested  chan struct{}
	restartOnce       sync.Once
}

type soacEvent struct {
	ClientID string `json:"client_id"`
	Data     struct {
		AppControlID string `json:"app_control_id"`
		GzipSDP      string `json:"gzip_sdp"`
		SDP          string `json:"sdp"`
		Type         string `json:"type"`
		IceID        string `json:"ice_id"`
		Candidate    struct {
			Candidate     string `json:"candidate"`
			SDPMLineIndex uint16 `json:"sdpMLineIndex"`
			SDPMid        string `json:"sdpMid"`
		} `json:"candidate"`
	} `json:"data"`
}

func newPeer(signal *signaling.Client, network settings.Network) *Peer {
	return &Peer{
		sig:                 signal,
		network:             network,
		controlReady:        make(chan struct{}),
		controlHandlerReady: make(chan struct{}),
		tcpHandlerReady:     make(chan struct{}),
		udpHandlerReady:     make(chan struct{}),
		restartRequested:    make(chan struct{}),
		statsDone:           make(chan struct{}),
	}
}

func newConfiguredPeer(cfg *Config) (*Peer, error) {
	network, err := cfg.Network.Resolve()
	if err != nil {
		return nil, err
	}
	p := newPeer(cfg.Signal, network)
	p.official = cfg.Official
	if useQUIC(network, p.official != nil) {
		p.bond = cfg.Bond
		if p.bond != nil {
			p.quicCert, err = p.bond.certificate()
		} else {
			p.quicCert, err = quicCertificate()
		}
		if err != nil {
			return nil, err
		}
	}
	return p, nil
}

// NewController creates a controller peer and initiates the control handshake.
func NewController(cfg *Config) (*Peer, error) {
	p, err := newConfiguredPeer(cfg)
	if err != nil {
		return nil, err
	}
	identity := (&auth.Config{Platform: cfg.Platform, VersionName: cfg.VersionName}).Identity()
	appControlID := cfg.AppControlID
	if appControlID == "" {
		var err error
		appControlID, err = randomUUID()
		if err != nil {
			return nil, err
		}
	}

	p.appControlID = appControlID
	p.sdpOfferFile = cfg.SDPOfferFile
	p.sdpAnswerFile = cfg.SDPAnswerFile
	p.transportMode = cfg.TransportMode
	p.versionName = identity.VersionName
	p.capability = append([]byte(nil), cfg.Capability...)
	p.ackCh = make(chan *ControlAckData, 1)

	// Register soac handler before starting
	cfg.Signal.On("soac", p.handleSOAC)

	// The official controller refreshes the reconnect key before its first
	// control event. The signaling gateway rejects control with 100001 without
	// this server-side state update.
	if cfg.Passive {
		// Room-file controller: the signaling token belongs to the guest's
		// controlled-side session, so controller-role events are rejected.
		// Use the controlled-side room-info path instead of the control
		// handshake and let the normal soac exchange carry the WebRTC setup.
		info, err := cfg.Signal.RequestRoomInfo()
		if err != nil {
			return nil, fmt.Errorf("room info: %w", err)
		}
		p.clientID = info.ClientID
		p.routingClientID = info.ClientID
		p.iceID = info.ClientID
		logging.Debugf("[peer] passive controller room info: room_id=%s client_id=%s",
			info.RoomID, info.ClientID)
		return p, nil
	}
	if _, err := cfg.Signal.RefreshReconnectKey(); err != nil {
		return nil, fmt.Errorf("refresh reconnect key: %w", err)
	}

	// Step 1: send control event, wait for ACK
	if err := p.sendControl(cfg.DeviceID); err != nil {
		return nil, fmt.Errorf("send control: %w", err)
	}

	select {
	case ack := <-p.ackCh:
		if ack.Code != 0 {
			return nil, &ControlError{Code: ack.Code, Message: ack.Msg}
		}
		p.clientID = ack.ClientID
		p.routingClientID = ack.ClientID
		p.iceID = ack.IceID
		p.ack = ack
		logging.Debugf("[peer] control ack: client_id=%s ice_id=%s force_relay=%v ice_servers=%d",
			ack.ClientID, ack.IceID, ack.ForceRelay, len(ack.ICEServers))
		return p, nil
	case <-cfg.Signal.Done():
		return nil, fmt.Errorf("signaling closed while waiting for control ack")
	case <-time.After(time.Duration(p.network.ControlAckTimeoutSeconds) * time.Second):
		return nil, fmt.Errorf("timeout waiting for control ack after %s", time.Duration(p.network.ControlAckTimeoutSeconds)*time.Second)
	}
}

// NewControlled creates a peer that answers a controller's soac offer. It is
// the UULink-side replacement for running the official controlled client.
func NewControlled(cfg *Config) (*Peer, error) {
	p, err := newConfiguredPeer(cfg)
	if err != nil {
		return nil, err
	}
	p.controlledReady = make(chan struct{})

	cfg.Signal.On("be-controlled", p.handleControlledInfo)

	// A controller can emit its offer immediately after room/create returns,
	// before this process has completed room_info. Cache early offers until the
	// controlled peer knows its signaling client_id.
	cfg.Signal.On("soac", func(ev *signaling.Event) {
		select {
		case <-p.controlledReady:
			p.handleControlledSOAC(ev)
		default:
			p.mu.Lock()
			p.pendingSOAC = append(p.pendingSOAC, ev)
			p.mu.Unlock()
		}
	})
	info, err := cfg.Signal.RequestRoomInfo()
	if err != nil {
		return nil, fmt.Errorf("room info: %w", err)
	}
	p.soacMu.Lock()
	p.roomSTUNServers = append([]string(nil), info.STUNServers...)
	p.soacMu.Unlock()
	if _, err := cfg.Signal.RefreshReconnectKey(); err != nil {
		return nil, fmt.Errorf("refresh reconnect key: %w", err)
	}
	p.clientID = info.ClientID
	logging.Debugf("[peer] controlled room info: room_id=%s client_id=%s device_id=%s",
		info.RoomID, info.ClientID, info.DeviceID)

	p.mu.Lock()
	pending := append([]*signaling.Event(nil), p.pendingSOAC...)
	p.pendingSOAC = nil
	p.mu.Unlock()
	close(p.controlledReady)
	for _, ev := range pending {
		p.handleControlledSOAC(ev)
	}
	return p, nil
}

// sendControl emits the control event with the ConnectOptions protobuf.
func (p *Peer) sendControl(deviceID string) error {
	if deviceID == "" {
		return fmt.Errorf("this machine has no device_id; run uulink login to register it")
	}
	pb := gvpb.ConnectOptions(deviceID, p.versionName, p.capability)

	streamerData := map[string]any{
		"control_id": p.appControlID,
		"device_capability": map[string]any{
			"display_info":           []any{},
			"video_codec_capability": []any{},
			"ice_id":                 "",
		},
	}
	sdJSON, _ := json.Marshal(streamerData)

	payload := map[string]any{
		"app_control_id": p.appControlID,
		"app_data":       map[string]any{"_placeholder": true, "num": 0},
		"streamer_data":  string(sdJSON),
	}

	return p.sig.EmitBinaryWithAckCount("control", payload, pb, 2, func(arr []json.RawMessage) {
		// arr = ["success", {data}]
		if len(arr) < 2 {
			logging.Debugf("[peer] control ack malformed: %v", arr)
			return
		}
		var probe struct {
			ReconnectKey string `json:"reconnect_key"`
		}
		if err := json.Unmarshal(arr[1], &probe); err == nil && probe.ReconnectKey != "" {
			logging.Debugf("[peer] control reconnect key refreshed (key length %d)", len(probe.ReconnectKey))
			return
		}
		var data ControlAckData
		if err := json.Unmarshal(arr[1], &data); err != nil {
			// some acks are ["success", {"reconnect_key":...}] - not our ack
			logging.Debugf("[peer] control ack parse: %v (%s)", err, string(arr[1])[:min(len(string(arr[1])), 100)])
			return
		}
		if data.Code != 0 {
			logging.Debugf("[peer] control ack rejected: %s", string(arr[1]))
		}
		// Only the first ack matters; a duplicate must not block the
		// signaling read loop.
		select {
		case p.ackCh <- &data:
		default:
			logging.Debugf("[peer] duplicate control ack ignored")
		}
	})
}

// Connect creates the PeerConnection with TURN servers from the control ack
// (or the provided override), creates data channels, sends the SDP offer via soac.
type bufferedNet struct {
	bufferBytes int
	transport.Net
}

func (b *bufferedNet) ListenUDP(network string, locAddr *net.UDPAddr) (transport.UDPConn, error) {
	conn, err := b.Net.ListenUDP(network, locAddr)
	if err == nil {
		if uconn, ok := conn.(*net.UDPConn); ok {
			_ = uconn.SetReadBuffer(b.bufferBytes)
			_ = uconn.SetWriteBuffer(b.bufferBytes)
		}
	}
	return conn, err
}

func (b *bufferedNet) ListenPacket(network string, address string) (net.PacketConn, error) {
	conn, err := b.Net.ListenPacket(network, address)
	if err == nil {
		if uconn, ok := conn.(*net.UDPConn); ok {
			_ = uconn.SetReadBuffer(b.bufferBytes)
			_ = uconn.SetWriteBuffer(b.bufferBytes)
		}
	}
	return conn, err
}

func (b *bufferedNet) DialUDP(network string, laddr, raddr *net.UDPAddr) (transport.UDPConn, error) {
	conn, err := b.Net.DialUDP(network, laddr, raddr)
	if err == nil {
		if uconn, ok := conn.(*net.UDPConn); ok {
			_ = uconn.SetReadBuffer(b.bufferBytes)
			_ = uconn.SetWriteBuffer(b.bufferBytes)
		}
	}
	return conn, err
}

func webRTCSettings(network settings.Network) webrtc.SettingEngine {
	s := webrtc.SettingEngine{LoggerFactory: newPionLoggerFactory()}
	// Keep duplicate detection across a longer run of out-of-order DATA.
	// On a fast path a short delay can put hundreds of records ahead.
	s.SetDTLSReplayProtectionWindow(1024)
	s.DetachDataChannels()
	s.EnableDataChannelBlockWrite(true)
	s.EnableSCTPZeroChecksum(true)
	s.SetSCTPFastRtxWnd(64 << 10)
	s.SetSCTPMaxReceiveBufferSize(uint32(network.SCTPReceiveBufferBytes))
	s.SetSCTPMinCwnd(uint32(network.SCTPMinCwndBytes))
	s.SetSCTPCwndCAStep(uint32(network.SCTPCwndCAStepBytes))
	s.SetSCTPRTOMax(time.Duration(network.SCTPRTOMaxMS) * time.Millisecond)
	return s
}

func newWebRTCAPI(network settings.Network) *webrtc.API {
	s := webRTCSettings(network)
	if stdNet, err := stdnet.NewNet(); err == nil {
		s.SetNet(&bufferedNet{Net: stdNet, bufferBytes: network.UDPBufferBytes})
	}
	return webrtc.NewAPI(webrtc.WithSettingEngine(s))
}

func (p *Peer) Connect(iceServers []webrtc.ICEServer) error {
	if iceServers == nil && p.ack != nil {
		iceServers = p.ack.WebRTCICEServers()
		logging.Debugf("[peer] using %d ICE servers from control ack", len(iceServers))
	}
	serverRequiresRelay := p.ack != nil && p.ack.ForceRelay
	mode := resolveTransportMode(p.transportMode, serverRequiresRelay)
	if mode != TransportAuto && mode != TransportRelay {
		return fmt.Errorf("invalid transport mode %q", mode)
	}
	if mode == TransportRelay && !hasTURNServer(iceServers) {
		return fmt.Errorf("transport relay requires a TURN server but none was supplied")
	}

	p.mu.Lock()
	p.effectiveTransportMode = mode
	p.mu.Unlock()

	rtcCfg := webrtc.Configuration{
		ICEServers:         iceServers,
		ICETransportPolicy: transportICEPolicy(mode),
	}
	logging.Infof("[peer] transport mode=%s server_requires_relay=%v", mode.String(), serverRequiresRelay)

	pc, err := p.newPeerConnection(rtcCfg)
	if err != nil {
		return fmt.Errorf("new peer connection: %w", err)
	}
	p.attachPeerConnection(pc)

	pc.OnICECandidate(p.onICECandidate)
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		logging.Infof("[peer] connection state: %s", state.String())
		p.logConnectionStats(pc, "controller")
	})
	pc.OnICEConnectionStateChange(func(state webrtc.ICEConnectionState) {
		logging.Debugf("[peer] ICE state: %s", state.String())
		if state == webrtc.ICEConnectionStateConnected && p.onICEConnected != nil {
			go p.onICEConnected()
		}
	})
	pc.SCTP().Transport().ICETransport().OnSelectedCandidatePairChange(func(pair *webrtc.ICECandidatePair) {
		p.setSelectedCandidatePair(pc, "controller", pair)
	})
	pc.OnDataChannel(p.acceptDataChannel)
	if p.official != nil {
		if err := p.official.open(p, pc); err != nil {
			return err
		}
	} else {
		control, err := pc.CreateDataChannel("control", nil)
		if err != nil {
			return fmt.Errorf("create control channel: %w", err)
		}
		p.attachControl(control)
	}

	offer, err := pc.CreateOffer(nil)
	if err != nil {
		return fmt.Errorf("create offer: %w", err)
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		return fmt.Errorf("set local description: %w", err)
	}

	// Send soac offer with gzip SDP attachment
	gz, err := gzipCompress([]byte(p.wireSDP(offer.SDP, nil)))
	if err != nil {
		return fmt.Errorf("gzip sdp: %w", err)
	}

	payload := map[string]any{
		"client_id": p.routingClientID,
		"data": map[string]any{
			"app_control_id":   p.appControlID,
			"gzip_sdp":         map[string]any{"_placeholder": true, "num": 0},
			"ice_id":           p.iceID,
			"ice_network_type": 3,
			"sdp":              "",
			"type":             "offer",
		},
	}

	if p.sdpOfferFile != "" {
		// File-based SDP exchange: wait for ICE gathering to finish so the
		// serialized local description contains all candidates, then write
		// the offer and poll for the guest's answer file.
		gatherDone := webrtc.GatheringCompletePromise(pc)
		<-gatherDone
		complete := pc.LocalDescription()
		offerData, err := json.Marshal(map[string]string{
			"type": "offer",
			"sdp":  p.wireSDP(complete.SDP, nil),
		})
		if err != nil {
			return fmt.Errorf("marshal file offer: %w", err)
		}
		if err := os.WriteFile(p.sdpOfferFile, offerData, 0600); err != nil {
			return fmt.Errorf("write offer file: %w", err)
		}
		logging.Debugf("[peer] wrote file offer to %s (sdp %d bytes)", p.sdpOfferFile, len(complete.SDP))

		answerData, err := waitForFile(p.sdpAnswerFile, 90*time.Second)
		if err != nil {
			return fmt.Errorf("wait for answer file: %w", err)
		}
		var answerDesc struct {
			Type string `json:"type"`
			SDP  string `json:"sdp"`
		}
		if err := json.Unmarshal(answerData, &answerDesc); err != nil {
			return fmt.Errorf("parse answer file: %w", err)
		}
		if answerDesc.Type != "answer" || answerDesc.SDP == "" {
			return fmt.Errorf("answer file has type=%q or empty sdp", answerDesc.Type)
		}
		answer := webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answerDesc.SDP}
		if err := pc.SetRemoteDescription(answer); err != nil {
			return fmt.Errorf("set file answer: %w", err)
		}
		logging.Debugf("[peer] applied file answer from %s (sdp %d bytes)", p.sdpAnswerFile, len(answerDesc.SDP))
		return nil
	}

	logging.Debugf("[peer] sending soac offer (sdp %d bytes, gzip %d)", len(offer.SDP), len(gz))
	return p.sig.EmitBinary("soac", payload, gz)
}

func waitForFile(path string, timeout time.Duration) ([]byte, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil && len(data) > 0 {
			return data, nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return nil, fmt.Errorf("timeout waiting for %s", path)
}

func (p *Peer) onICECandidate(candidate *webrtc.ICECandidate) {
	if candidate == nil {
		return
	}
	cand := candidate.ToJSON()
	sdpMid := ""
	if cand.SDPMid != nil {
		sdpMid = *cand.SDPMid
	}
	mline := uint16(0)
	if cand.SDPMLineIndex != nil {
		mline = *cand.SDPMLineIndex
	}

	payload := map[string]any{
		"client_id": p.routingClientID,
		"data": map[string]any{
			"app_control_id": p.appControlID,
			"candidate": map[string]any{
				"candidate":     cand.Candidate,
				"sdpMLineIndex": mline,
				"sdpMid":        sdpMid,
			},
			"ice_id": p.iceID,
			"type":   "candidate",
		},
	}

	if err := p.sig.Emit("soac", payload); err != nil {
		logging.Errorf("[peer] send candidate error: %v", err)
	}
}

// handleSOAC processes incoming soac events (answer + candidates).
func (p *Peer) handleSOAC(ev *signaling.Event) {
	msg, ok := parseSOACEvent(ev)
	if !ok {
		logging.Errorf("[peer] soac parse error")
		return
	}

	switch msg.Data.Type {
	case "answer":
		sdp := msg.Data.SDP
		if sdp == "" && msg.Data.GzipSDP != "" && !strings.HasPrefix(msg.Data.GzipSDP, "{") {
			// gzip_sdp placeholder was spliced with decompressed content
			sdp = msg.Data.GzipSDP
		}
		if sdp == "" {
			logging.Errorf("[peer] answer with empty sdp")
			return
		}
		answer := webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: sdp}
		if err := p.pc.SetRemoteDescription(answer); err != nil {
			logging.Errorf("[peer] set remote answer error: %v", err)
		} else {
			logging.Debugf("[peer] remote answer set (sdp %d bytes)", len(sdp))
			p.drainPendingCandidates()
		}

	case "candidate":
		p.addRemoteCandidate(webrtc.ICECandidateInit{
			Candidate:     msg.Data.Candidate.Candidate,
			SDPMid:        &msg.Data.Candidate.SDPMid,
			SDPMLineIndex: &msg.Data.Candidate.SDPMLineIndex,
		})

	default:
		logging.Debugf("[peer] soac type=%s ignored", msg.Data.Type)
	}
}

func parseSOACEvent(ev *signaling.Event) (soacEvent, bool) {
	var msg soacEvent
	if len(ev.Args) == 0 {
		return msg, false
	}
	if err := json.Unmarshal(ev.Args[0], &msg); err != nil {
		return msg, false
	}
	return msg, true
}

func (p *Peer) handleControlledSOAC(ev *signaling.Event) {
	p.soacMu.Lock()
	defer p.soacMu.Unlock()

	select {
	case <-p.statsDone:
		return
	default:
	}
	msg, ok := parseSOACEvent(ev)
	if !ok {
		logging.Errorf("[peer] controlled soac parse error")
		return
	}

	switch msg.Data.Type {
	case "offer":
		if p.pc != nil {
			if msg.Data.IceID != "" && msg.Data.IceID != p.iceID {
				p.restartOnce.Do(func() { close(p.restartRequested) })
				logging.Infof("[peer] replacement controller offer; requesting fresh session")
			}
			logging.Debugf("[peer] controlled peer already has an offer; ignoring duplicate")
			return
		}
		if err := p.answerControlledOffer(msg); err != nil {
			// Drop the half-built connection so the controller's next offer is
			// answered instead of being rejected as a duplicate.
			p.resetControlledConnection()
			logging.Errorf("[peer] controlled offer failed: %v", err)
		}

	case "candidate":
		if msg.Data.IceID != "" && msg.Data.IceID != p.iceID {
			return
		}
		if p.pc == nil {
			logging.Debugf("[peer] controlled candidate before offer ignored")
			return
		}
		p.addRemoteCandidate(webrtc.ICECandidateInit{
			Candidate:     msg.Data.Candidate.Candidate,
			SDPMid:        &msg.Data.Candidate.SDPMid,
			SDPMLineIndex: &msg.Data.Candidate.SDPMLineIndex,
		})

	default:
		logging.Debugf("[peer] controlled soac type=%s ignored", msg.Data.Type)
	}
}

// answerControlledOffer builds the controlled-side PeerConnection for one soac
// offer and sends the answer. It must run with soacMu held.
func (p *Peer) answerControlledOffer(msg soacEvent) error {
	offer := webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: msg.Data.SDP}
	if offer.SDP == "" && msg.Data.GzipSDP != "" && !strings.HasPrefix(msg.Data.GzipSDP, "{") {
		offer.SDP = msg.Data.GzipSDP
	}
	if offer.SDP == "" {
		return fmt.Errorf("offer has empty SDP")
	}

	p.appControlID = msg.Data.AppControlID
	p.iceID = msg.Data.IceID
	// soac frames are routed by the controller's client_id. A controlled
	// peer echoes that ID rather than using its own room_info client_id.
	p.routingClientID = msg.ClientID

	urls, source := p.controlledSTUNServers(msg)
	logging.Infof("[peer] controlled STUN source=%s servers=%d", source, len(urls))
	pc, err := p.newPeerConnection(webrtc.Configuration{
		ICEServers: stunServers(urls),
	})
	if err != nil {
		return fmt.Errorf("new peer connection: %w", err)
	}
	p.attachPeerConnection(pc)
	pc.OnICECandidate(p.onICECandidate)
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		logging.Infof("[peer] connection state: %s", state.String())
		p.logConnectionStats(pc, "controlled")
	})
	pc.OnICEConnectionStateChange(func(state webrtc.ICEConnectionState) {
		logging.Debugf("[peer] ICE state: %s", state.String())
		if state == webrtc.ICEConnectionStateConnected && p.onICEConnected != nil {
			go p.onICEConnected()
		}
	})
	pc.SCTP().Transport().ICETransport().OnSelectedCandidatePairChange(func(pair *webrtc.ICECandidatePair) {
		p.setSelectedCandidatePair(pc, "controlled", pair)
	})
	pc.OnDataChannel(p.acceptDataChannel)

	if err := pc.SetRemoteDescription(offer); err != nil {
		return fmt.Errorf("set remote offer: %w", err)
	}
	p.drainPendingCandidates()

	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		return fmt.Errorf("create answer: %w", err)
	}
	if err := pc.SetLocalDescription(answer); err != nil {
		return fmt.Errorf("set local answer: %w", err)
	}

	gz, err := gzipCompress([]byte(p.wireSDP(answer.SDP, &offer)))
	if err != nil {
		return fmt.Errorf("gzip answer: %w", err)
	}
	payload := map[string]any{
		"client_id": p.routingClientID,
		"data": map[string]any{
			"app_control_id":   p.appControlID,
			"gzip_sdp":         map[string]any{"_placeholder": true, "num": 0},
			"ice_id":           p.iceID,
			"ice_network_type": 3,
			"sdp":              "",
			"type":             "answer",
		},
	}
	logging.Debugf("[peer] sending controlled soac answer (sdp %d bytes, gzip %d)",
		len(answer.SDP), len(gz))
	if err := p.sig.EmitBinary("soac", payload, gz); err != nil {
		return fmt.Errorf("send answer: %w", err)
	}
	return nil
}

// resetControlledConnection discards a failed controlled PeerConnection so the
// next offer can be answered. It must run with soacMu held.
func (p *Peer) resetControlledConnection() {
	p.mu.Lock()
	pc := p.pc
	p.pc = nil
	p.remoteDescSet = false
	p.pendingCandidates = nil
	p.mu.Unlock()
	if pc != nil {
		_ = pc.Close()
	}
}

func (p *Peer) addRemoteCandidate(cand webrtc.ICECandidateInit) {
	p.mu.Lock()
	p.remoteCandidates = append(p.remoteCandidates, cand.Candidate)
	if !p.remoteDescSet {
		p.pendingCandidates = append(p.pendingCandidates, cand)
		p.mu.Unlock()
		return
	}
	pc := p.pc
	p.mu.Unlock()
	if pc == nil {
		return
	}
	if err := pc.AddICECandidate(cand); err != nil {
		logging.Errorf("[peer] add candidate error: %v", err)
	}
}

func (p *Peer) drainPendingCandidates() {
	p.mu.Lock()
	p.remoteDescSet = true
	pending := append([]webrtc.ICECandidateInit(nil), p.pendingCandidates...)
	p.pendingCandidates = nil
	pc := p.pc
	p.mu.Unlock()
	if pc == nil {
		return
	}
	for _, cand := range pending {
		if err := pc.AddICECandidate(cand); err != nil {
			logging.Errorf("[peer] add pending candidate error: %v", err)
		}
	}
}

// OnICEConnected registers a callback fired once when ICE reaches the
// connected state. Used to start the mix-kcp send path at the right moment.
func (p *Peer) OnICEConnected(fn func()) {
	p.mu.Lock()
	p.onICEConnected = fn
	p.mu.Unlock()
}

// TransportMode returns the effective mode resolved before peer creation.
func (p *Peer) TransportMode() TransportMode {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.effectiveTransportMode == "" {
		return TransportAuto
	}
	return p.effectiveTransportMode
}

// SelectedPairMode reports the candidate type of the selected ICE pair.
func (p *Peer) SelectedPairMode() string {
	p.mu.Lock()
	pair := p.selectedPair
	p.mu.Unlock()
	if pair == nil {
		return "unavailable"
	}
	return candidatePairMode(pair)
}

// ConnectionStats summarizes the active ICE candidate pair and transport telemetry.
type ConnectionStats struct {
	BondBytesSent     uint64          `json:"bond_bytes_sent,omitempty"`
	BondBytesReceived uint64          `json:"bond_bytes_received,omitempty"`
	State             string          `json:"state,omitempty"`
	Mode              string          `json:"mode,omitempty"`
	TCPProtocol       string          `json:"tcp_protocol,omitempty"`
	QUIC              *QUICStats      `json:"quic,omitempty"`
	RTTMs             float64         `json:"rtt_ms,omitempty"`
	BytesSent         uint64          `json:"bytes_sent,omitempty"`
	BytesReceived     uint64          `json:"bytes_received,omitempty"`
	LocalAddr         string          `json:"local_addr,omitempty"`
	RemoteAddr        string          `json:"remote_addr,omitempty"`
	SCTP              *SCTPStats      `json:"sctp,omitempty"`
	ICE               *ICEDiagnostics `json:"ice,omitempty"`
	Probe             *PathProbeStats `json:"probe,omitempty"`
}

type ICEDiagnostics struct {
	Route           string `json:"route"`
	DirectPairs     int    `json:"direct_pairs"`
	DirectFailed    int    `json:"direct_failed"`
	DirectSucceeded int    `json:"direct_succeeded"`
	PacketsSent     uint32 `json:"packets_sent"`
	PacketsReceived uint32 `json:"packets_received"`
}

type SCTPStats struct {
	CongestionWindowBytes uint32  `json:"congestion_window_bytes"`
	ReceiverWindowBytes   uint32  `json:"receiver_window_bytes"`
	BufferedAmountBytes   int     `json:"buffered_amount_bytes"`
	SmoothedRTTMs         float64 `json:"smoothed_rtt_ms"`
}

// ConnectionStats reads the active ICE pair telemetry.
func (p *Peer) ConnectionStats() ConnectionStats {
	p.mu.Lock()
	pc := p.pc
	pair := p.selectedPair
	p.mu.Unlock()
	stats := p.statsForPair(pc, pair)
	p.mu.Lock()
	probe, link := p.pathProbe, p.bondLink
	p.mu.Unlock()
	if link != nil {
		stats.BondBytesSent = link.tx.Load()
		stats.BondBytesReceived = link.rx.Load()
	}
	if probe.Samples > 0 {
		stats.Probe = &probe
	}
	return stats
}

func (p *Peer) statsForPair(pc *webrtc.PeerConnection, pair *webrtc.ICECandidatePair) ConnectionStats {
	stats := connectionStats(pc, pair)
	if pc == nil || pc.ConnectionState() == webrtc.PeerConnectionStateClosed {
		return stats
	}
	select {
	case <-p.controlReady:
		stats.TCPProtocol = "sctp"
		p.mu.Lock()
		transport := p.quic
		p.mu.Unlock()
		if transport != nil {
			quicStats := transport.stats()
			stats.TCPProtocol, stats.QUIC = "quic", &quicStats
		}
	default:
	}
	if stats.ICE == nil {
		stats.ICE = &ICEDiagnostics{}
	}
	stats.ICE.diagnose(pc.GetStats(), stats.Mode, p.transportMode, p.ack != nil && p.ack.ForceRelay)
	return stats
}

func (diag *ICEDiagnostics) diagnose(report webrtc.StatsReport, mode string, policy TransportMode, forced bool) {
	for _, item := range report {
		pair, ok := item.(webrtc.ICECandidatePairStats)
		if !ok {
			continue
		}
		local, localOK := report[pair.LocalCandidateID].(webrtc.ICECandidateStats)
		remote, remoteOK := report[pair.RemoteCandidateID].(webrtc.ICECandidateStats)
		if !localOK || !remoteOK || local.CandidateType == webrtc.ICECandidateTypeRelay || remote.CandidateType == webrtc.ICECandidateTypeRelay {
			continue
		}
		diag.DirectPairs++
		switch pair.State {
		case webrtc.StatsICECandidatePairStateFailed:
			diag.DirectFailed++
		case webrtc.StatsICECandidatePairStateSucceeded:
			diag.DirectSucceeded++
		}
	}
	switch {
	case forced:
		diag.Route = "server_requires_relay"
	case policy == TransportRelay:
		diag.Route = "local_relay_policy"
	case mode == "direct":
		diag.Route = "direct"
	case diag.DirectPairs > 0 && diag.DirectFailed == diag.DirectPairs:
		diag.Route = "direct_checks_failed"
	case mode == "relay":
		diag.Route = "ice_selected_relay"
	default:
		diag.Route = "no_selected_pair"
	}
}

const (
	quicDegradedLossRate  = 0.08
	quicBloatMinRatio     = 3.0
	quicBloatMinExcess    = 150 * time.Millisecond
	probeDegradedMinCount = 3
	probeDegradedTimeout  = 0.30
)

func evaluateQUICQuality(qs QUICStats, probe PathProbeStats) (delay time.Duration, stalled bool) {
	srtt := time.Duration(qs.SmoothedRTTMs * float64(time.Millisecond))
	minRTT := time.Duration(qs.MinRTTMs * float64(time.Millisecond))
	if srtt > 0 {
		delay = time.Duration(float64(srtt) * (1 + qs.LossRate*10))
	}
	if qs.LossRate >= quicDegradedLossRate {
		stalled = true
	}
	if minRTT > 0 && srtt >= time.Duration(float64(minRTT)*quicBloatMinRatio) && srtt-minRTT >= quicBloatMinExcess {
		stalled = true
	}
	if probe.degraded() {
		stalled = true
	}
	return delay, stalled
}

func (p *Peer) PathQuality() (delay time.Duration, stalled bool) {
	p.mu.Lock()
	pc, transportQUIC, probe := p.pc, p.quic, p.recentProbe()
	p.mu.Unlock()
	if transportQUIC != nil {
		return evaluateQUICQuality(transportQUIC.stats(), probe)
	}
	if pc == nil || pc.SCTP() == nil {
		return 0, false
	}
	transport := pc.SCTP()
	stats := transport.Stats()
	if stats.CongestionWindow == 0 {
		return 0, false
	}
	buffered := transport.BufferedAmount()
	turns := 1 + float64(buffered)/float64(stats.CongestionWindow)
	return time.Duration(stats.SmoothedRoundTripTime * turns * float64(time.Second)), (buffered > 0 && stats.ReceiverWindow == 0) || probe.degraded()
}

// PathUsage keeps bonded bytes separate. The RTT on this session belongs
// to the ordinary transport, not the QUIC connection spanning the pool.
func (p *Peer) PathUsage() (sent, received, bondSent, bondReceived uint64, queue time.Duration) {
	p.mu.Lock()
	pc, q, link := p.pc, p.quic, p.bondLink
	p.mu.Unlock()
	if q != nil {
		st := q.stats()
		if st.MinRTTMs > 0 {
			queue = time.Duration(max(0, st.SmoothedRTTMs-st.MinRTTMs) * float64(time.Millisecond))
		}
		if link != nil {
			bondSent, bondReceived = link.tx.Load(), link.rx.Load()
		}
		return st.BytesSent - min(st.BytesLost, st.BytesSent), st.BytesReceived, bondSent, bondReceived, queue
	}
	if pc == nil || pc.SCTP() == nil {
		return 0, 0, 0, 0, 0
	}
	tr := pc.SCTP()
	st := tr.Stats()
	// A window of buffered data can simply be in flight.
	if st.CongestionWindow > 0 {
		excess := max(0, float64(tr.BufferedAmount())/float64(st.CongestionWindow)-1)
		queue = time.Duration(st.SmoothedRoundTripTime * excess * float64(time.Second))
	}
	return st.BytesSent, st.BytesReceived, 0, 0, queue
}

func connectionStats(pc *webrtc.PeerConnection, pair *webrtc.ICECandidatePair) ConnectionStats {
	if pc == nil {
		return ConnectionStats{}
	}
	state := pc.ConnectionState()
	out := ConnectionStats{
		State: state.String(),
	}
	if pair == nil || pair.Local == nil || pair.Remote == nil {
		return out
	}
	out.Mode = candidatePairMode(pair)
	out.LocalAddr = fmt.Sprintf("%s:%d/%s", pair.Local.Address, pair.Local.Port, pair.Local.Typ)
	out.RemoteAddr = fmt.Sprintf("%s:%d/%s", pair.Remote.Address, pair.Remote.Port, pair.Remote.Typ)
	if state == webrtc.PeerConnectionStateClosed || state == webrtc.PeerConnectionStateFailed {
		return out
	}
	transport := pc.SCTP()
	if stats, ok := transport.Transport().ICETransport().GetSelectedCandidatePairStats(); ok {
		if stats.CurrentRoundTripTime > 0 {
			out.RTTMs = stats.CurrentRoundTripTime * 1000
		}
		out.BytesSent = stats.BytesSent
		out.BytesReceived = stats.BytesReceived
		out.ICE = &ICEDiagnostics{PacketsSent: stats.PacketsSent, PacketsReceived: stats.PacketsReceived}
	}
	if stats := transport.Stats(); stats.MTU > 0 {
		out.SCTP = &SCTPStats{
			CongestionWindowBytes: stats.CongestionWindow,
			ReceiverWindowBytes:   stats.ReceiverWindow,
			BufferedAmountBytes:   transport.BufferedAmount(),
			SmoothedRTTMs:         stats.SmoothedRoundTripTime * 1000,
		}
	}
	return out
}

// ValidateTransportMode refuses to start the data plane when relay was
// required but the selected ICE pair is not relayed.
func (p *Peer) ValidateTransportMode() error {
	if p.TransportMode() != TransportRelay {
		return nil
	}
	mode := p.SelectedPairMode()
	if mode != "relay" {
		return fmt.Errorf("transport relay required but selected candidate pair mode=%s", mode)
	}
	return nil
}

// RemoteCandidates returns the remote ICE candidate strings received via soac
// candidate events (host candidates first — they carry the LAN address the
// official client sends mix-kcp frames to).
func (p *Peer) RemoteCandidates() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, len(p.remoteCandidates))
	copy(out, p.remoteCandidates)
	return out
}

// OnModeChange registers a callback invoked with "direct" or "relay" whenever
// a selected ICE candidate pair is established.
func (p *Peer) OnModeChange(fn func(string)) {
	p.mu.Lock()
	p.onModeChange = fn
	p.mu.Unlock()
}

func candidatePairMode(pair *webrtc.ICECandidatePair) string {
	if pair != nil && pair.Local != nil && pair.Remote != nil &&
		(pair.Local.Typ == webrtc.ICECandidateTypeRelay || pair.Remote.Typ == webrtc.ICECandidateTypeRelay) {
		return "relay"
	}
	return "direct"
}

func (p *Peer) setSelectedCandidatePair(pc *webrtc.PeerConnection, role string, pair *webrtc.ICECandidatePair) {
	if pair == nil || pair.Local == nil || pair.Remote == nil {
		logging.Warnf("[peer] selected candidate pair unavailable")
		return
	}

	p.mu.Lock()
	if p.iceSelected.IsZero() {
		p.iceSelected = time.Now()
	}
	p.selectedPair = pair
	running := p.statsRunning
	p.statsRunning = true
	callback := p.onModeChange
	p.mu.Unlock()
	if !running {
		go p.statsLoop(pc, role)
	}
	p.logConnectionStats(pc, role)
	if callback != nil {
		callback(candidatePairMode(pair))
	}
}

func (p *Peer) statsLoop(pc *webrtc.PeerConnection, role string) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-p.statsDone:
			return
		case <-ticker.C:
			p.logConnectionStats(pc, role)
		}
	}
}

func (p *Peer) logConnectionStats(pc *webrtc.PeerConnection, role string) {
	p.mu.Lock()
	pair := p.selectedPair
	p.mu.Unlock()
	stats := p.statsForPair(pc, pair)
	if stats.ICE != nil {
		logging.Debugf("[%s peer] ICE route=%s direct_pairs=%d failed=%d succeeded=%d", role, stats.ICE.Route, stats.ICE.DirectPairs, stats.ICE.DirectFailed, stats.ICE.DirectSucceeded)
	}
	if stats.Mode == "" {
		return
	}

	if stats.State == webrtc.PeerConnectionStateClosed.String() || stats.State == webrtc.PeerConnectionStateFailed.String() {
		logging.Infof("[%s peer] connection status: state=%s mode=%s", role, stats.State, stats.Mode)
		return
	}
	rtt := "unavailable"
	if stats.RTTMs > 0 {
		rtt = strconv.FormatFloat(stats.RTTMs, 'f', 1, 64) + "ms"
	}
	var transportStats string
	if stats.QUIC != nil {
		transportStats = fmt.Sprintf(" tcp_protocol=quic quic_srtt=%.1fms quic_lost=%d",
			stats.QUIC.SmoothedRTTMs, stats.QUIC.PacketsLost)
		if stats.QUIC.LossRate > 0 {
			transportStats += fmt.Sprintf(" quic_loss=%.1f%%", stats.QUIC.LossRate*100)
		}
	} else if stats.SCTP != nil {
		transportStats = fmt.Sprintf(" sctp_cwnd=%dB sctp_rwnd=%dB sctp_srtt=%.1fms sctp_buffered=%dB",
			stats.SCTP.CongestionWindowBytes, stats.SCTP.ReceiverWindowBytes, stats.SCTP.SmoothedRTTMs, stats.SCTP.BufferedAmountBytes)
	}
	logging.Infof(
		"[%s peer] connection status: state=%s mode=%s local=%s remote=%s rtt=%s sent=%dB received=%dB%s",
		role, stats.State, stats.Mode, stats.LocalAddr, stats.RemoteAddr, rtt, stats.BytesSent, stats.BytesReceived, transportStats,
	)
}

// Close shuts down the peer connection.
func (p *Peer) Close() error {
	p.mu.Lock()
	select {
	case <-p.statsDone:
		p.mu.Unlock()
		return nil
	default:
		close(p.statsDone)
	}
	pc, transport := p.pc, p.quic
	p.mu.Unlock()
	if transport != nil {
		transport.close()
	}
	if pc != nil {
		return pc.Close()
	}
	return nil
}

func gzipCompress(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(data); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func randomUUID() (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return id.String(), nil
}

// RestartRequested closes when this room receives a new controller incarnation.
func (p *Peer) RestartRequested() <-chan struct{} { return p.restartRequested }

// ConnectionState returns a synchronized snapshot for transport watchdogs.
func (p *Peer) ConnectionState() string {
	p.mu.Lock()
	pc := p.pc
	p.mu.Unlock()
	if pc == nil {
		return "new"
	}
	return pc.ConnectionState().String()
}

func stunServers(urls []string) []webrtc.ICEServer {
	if len(urls) == 0 {
		return nil
	}
	return []webrtc.ICEServer{{URLs: append([]string(nil), urls...)}}
}
