//go:build integration

package peer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/datachannel"
	"github.com/pion/stun/v3"
	"github.com/pion/webrtc/v4"
	"github.com/wsyzxjn/uulink/pkg/proto/gvpb"
	"github.com/wsyzxjn/uulink/pkg/settings"
	"github.com/wsyzxjn/uulink/pkg/signaling"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

type fakeSignalingServer struct {
	server            *httptest.Server
	mu                sync.Mutex
	writeMu           sync.Mutex
	conns             map[string]*websocket.Conn
	pending           map[string]string
	controlledSOAC    []string
	controllerEvents  []string
	controlOptions    []byte
	controlledSTUNURL string
	roomSTUNURL       string
}

func newFakeSignalingServer() *fakeSignalingServer {
	s := &fakeSignalingServer{
		conns:   make(map[string]*websocket.Conn),
		pending: make(map[string]string),
	}
	s.server = httptest.NewServer(s)
	return s
}

func (s *fakeSignalingServer) URL() string {
	return strings.Replace(s.server.URL, "http://", "ws://", 1) + "/"
}

func (s *fakeSignalingServer) Close() {
	s.mu.Lock()
	conns := make([]*websocket.Conn, 0, len(s.conns))
	for _, conn := range s.conns {
		conns = append(conns, conn)
	}
	s.mu.Unlock()
	for _, conn := range conns {
		conn.Close()
	}
	s.server.Close()
}

func (s *fakeSignalingServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	role := "controlled"
	if r.Header.Get("X-Param-Controlling") == "1" {
		role = "controller"
	}

	conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	s.mu.Lock()
	s.conns[role] = conn
	s.mu.Unlock()

	s.write(conn, `0{"sid":"fake","pingInterval":1000000,"pingTimeout":1000000}`)
	for {
		messageType, msg, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if messageType == websocket.TextMessage {
			if err := s.handleText(role, conn, string(msg)); err != nil {
				return
			}
			continue
		}
		s.handleBinary(role, msg)
	}
}

func (s *fakeSignalingServer) handleText(role string, conn *websocket.Conn, text string) error {
	switch {
	case text == "40":
		s.write(conn, `40{"sid":"fake-connected"}`)
	case text == "2":
		s.write(conn, "3")
	case strings.HasPrefix(text, "42"):
		if strings.Contains(text, `"room_info"`) {
			rest := text[2:]
			before, _, ok := strings.Cut(rest, "[")
			if !ok {
				return nil
			}
			ackID := before
			reply := map[string]any{"room_id": "fake-room", "you": map[string]string{"client_id": "controlled-client", "device_id": "controlled-device"}}
			if s.roomSTUNURL != "" {
				reply["iceServers"] = []any{map[string]any{"urls": s.roomSTUNURL}}
			}
			body, _ := json.Marshal([]any{reply})
			s.write(conn, "43"+ackID+string(body))
			return nil
		}
		if strings.Contains(text, `"refresh_reconnect_key"`) {
			rest := text[2:]
			before, _, ok := strings.Cut(rest, "[")
			if !ok {
				return nil
			}
			ackID := before
			if role == "controller" {
				s.recordControllerEvent("refresh_reconnect_key")
			}
			s.write(conn, `43`+ackID+`["success",{"reconnect_key":"fake-reconnect-key"}]`)
			return nil
		}
		if strings.Contains(text, `"soac"`) {
			if role == "controlled" {
				s.mu.Lock()
				s.controlledSOAC = append(s.controlledSOAC, text)
				s.mu.Unlock()
			}
			s.routeText(otherRole(role), text)
		}
	case strings.HasPrefix(text, "45"):
		s.mu.Lock()
		s.pending[role] = text
		s.mu.Unlock()
	}
	return nil
}

func (s *fakeSignalingServer) handleBinary(role string, attachment []byte) {
	s.mu.Lock()
	text := s.pending[role]
	delete(s.pending, role)
	s.mu.Unlock()
	if text == "" {
		return
	}

	if strings.Contains(text, `"control"`) && role == "controller" {
		s.recordControllerEvent("control")
		s.mu.Lock()
		s.controlOptions = append([]byte(nil), attachment[1:]...)
		s.mu.Unlock()
		rest := text[3:]
		dash := strings.IndexByte(rest, '-')
		if dash < 0 {
			return
		}
		rest = rest[dash+1:]
		before, _, ok := strings.Cut(rest, "[")
		if !ok {
			return
		}
		ackID := before
		if s.controlledSTUNURL != "" {
			payload, _ := json.Marshal([]any{"be-controlled", map[string]any{
				"client_id": "controller-client", "ice_id": "fake-ice",
				"iceServers": []any{map[string]any{"urls": s.controlledSTUNURL}},
			}})
			s.routeText("controlled", "42"+string(payload))
		}
		conn := s.connection(role)
		if conn != nil {
			s.write(conn, `43`+ackID+`["success",{"code":0,"client_id":"controller-client","ice_id":"fake-ice","force_relay":false,"iceServers":[]}]`)
		}
		return
	}

	if strings.Contains(text, `"soac"`) {
		if role == "controlled" {
			s.mu.Lock()
			s.controlledSOAC = append(s.controlledSOAC, text)
			s.mu.Unlock()
		}
		other := s.connection(otherRole(role))
		if other == nil {
			return
		}
		s.write(other, text)
		s.writeMessage(other, websocket.BinaryMessage, attachment)
	}
}

func (s *fakeSignalingServer) recordControllerEvent(event string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.controllerEvents = append(s.controllerEvents, event)
}

func (s *fakeSignalingServer) ControllerEvents() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.controllerEvents...)
}

func (s *fakeSignalingServer) ControlledSOACFrames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.controlledSOAC...)
}

func (s *fakeSignalingServer) connection(role string) *websocket.Conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns[role]
}

func (s *fakeSignalingServer) routeText(role, text string) {
	conn := s.connection(role)
	if conn != nil {
		s.write(conn, text)
	}
}

func (s *fakeSignalingServer) write(conn *websocket.Conn, text string) {
	s.writeMessage(conn, websocket.TextMessage, []byte(text))
}

func (s *fakeSignalingServer) writeMessage(conn *websocket.Conn, messageType int, data []byte) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_ = conn.WriteMessage(messageType, data)
}

func otherRole(role string) string {
	if role == "controller" {
		return "controlled"
	}
	return "controller"
}

func TestControllerAndControlledPeersCarrySymmetricTunnel(t *testing.T) {
	testSymmetricTunnel(t, false, false, false)
}

func TestOfficialPortMappingCarriesSymmetricTunnel(t *testing.T) {
	testSymmetricTunnel(t, true, false, false)
}

func TestOfficialFileReceivesLargeMappingMessage(t *testing.T) {
	timeout := 5 * time.Second
	sender, receiver := localPeerPair(t, settings.Defaults())
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	channels := NewOfficialChannels(timeout)
	received := make(chan []byte, 1)
	channels.OnFrame(func(raw []byte) { received <- bytes.Clone(raw) })
	receiver.pc.OnDataChannel(func(dc *webrtc.DataChannel) { channels.attach(receiver, dc, false) })
	file, err := sender.openChannel(ctx, officialFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	message := gvpb.Message{PortMappingFrame: &gvpb.PortMappingFrame{
		SessionID: "1", RuleID: "42", StreamID: "1", Type: gvpb.TypeData, Payload: make([]byte, 64<<10),
	}}
	raw, err := message.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteDataChannel(raw, true); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-received:
		if !bytes.Equal(got, raw) {
			t.Fatalf("FILE message changed: got %d bytes, want %d", len(got), len(raw))
		}
	case <-ctx.Done():
		t.Fatal("timed out receiving the 64 KiB mapping payload and its protobuf envelope")
	}
}

func testSymmetricTunnel(t *testing.T, official, controllerQUIC, controlledQUIC bool) {
	targetLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen target: %v", err)
	}
	defer targetLn.Close()
	go func() {
		for {
			conn, err := targetLn.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				if official {
					_, _ = io.Copy(conn, conn)
					return
				}
				payload, err := io.ReadAll(conn)
				if err == nil {
					_, _ = conn.Write(payload)
				}
			}()
		}
	}()

	stunConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer stunConn.Close()
	queriedSTUN := make(chan struct{}, 1)
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := stunConn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			request := &stun.Message{Raw: append([]byte(nil), buf[:n]...)}
			if request.Decode() != nil || request.Type != stun.BindingRequest {
				continue
			}
			response, err := stun.Build(stun.NewTransactionIDSetter(request.TransactionID), stun.BindingSuccess, &stun.XORMappedAddress{IP: from.IP, Port: from.Port})
			if err != nil {
				return
			}
			_, _ = stunConn.WriteToUDP(response.Raw, from)
			select {
			case queriedSTUN <- struct{}{}:
			default:
			}
		}
	}()
	fake := newFakeSignalingServer()
	fake.controlledSTUNURL = fmt.Sprintf("stun:127.0.0.1:%d", stunConn.LocalAddr().(*net.UDPAddr).Port)
	fake.roomSTUNURL = fake.controlledSTUNURL
	defer fake.Close()

	controllerSignal, err := signaling.Connect(&signaling.ConnectConfig{
		GatewayURL:  fake.URL(),
		NRDAuth:     "test",
		Controlling: true,
	})
	if err != nil {
		t.Fatalf("connect controller signaling: %v", err)
	}
	defer controllerSignal.Close()

	controlledSignal, err := signaling.Connect(&signaling.ConnectConfig{
		GatewayURL:  fake.URL(),
		NRDAuth:     "test",
		Controlling: false,
	})
	if err != nil {
		t.Fatalf("connect controlled signaling: %v", err)
	}
	defer controlledSignal.Close()

	var servingChannels, joiningChannels *OfficialChannels
	if official {
		servingChannels = NewOfficialChannels(5 * time.Second)
		joiningChannels = NewOfficialChannels(5 * time.Second)
		joiningChannels.SyncConnectType = true
	}
	controlled, err := NewControlled(&Config{
		Official: servingChannels,
		Signal:   controlledSignal,
		Network:  settings.Network{EnableQUIC: settings.BoolPtr(controlledQUIC)},
	})
	if err != nil {
		t.Fatalf("new controlled: %v", err)
	}
	defer controlled.Close()
	controlled.soacMu.Lock()
	roomURLs := append([]string(nil), controlled.roomSTUNServers...)
	controlled.soacMu.Unlock()
	if len(roomURLs) != 1 || roomURLs[0] != fake.roomSTUNURL {
		t.Fatalf("room_info STUN metadata not applied: %v", roomURLs)
	}

	controller, err := NewController(&Config{
		Official:    joiningChannels,
		Signal:      controllerSignal,
		VersionName: "5.2.1",
		Network:     settings.Network{EnableQUIC: settings.BoolPtr(controllerQUIC)},
		DeviceID:    "controller-device",
	})
	if err != nil {
		t.Fatalf("new controller: %v", err)
	}
	defer controller.Close()
	fake.mu.Lock()
	options := append([]byte(nil), fake.controlOptions...)
	fake.mu.Unlock()
	if !bytes.Equal(options, gvpb.ConnectOptions("controller-device", "5.2.1", nil)) {
		t.Fatalf("control did not send the configured device and version: %x", options)
	}

	if err := controller.Connect(nil); err != nil {
		t.Fatalf("controller connect: %v", err)
	}
	select {
	case <-queriedSTUN:
	case <-time.After(5 * time.Second):
		t.Fatal("controlled peer did not query the gateway-provided STUN server")
	}

	select {
	case <-controller.ControlReady():
	case <-time.After(10 * time.Second):
		t.Fatal("timeout waiting for controller control channel")
	}
	select {
	case <-controlled.ControlReady():
	case <-time.After(10 * time.Second):
		t.Fatal("timeout waiting for controlled control channel")
	}

	const ruleID = "3001"
	makeTunnel := func(p *Peer, controlling bool) *tunnel.Tunnel {
		t.Helper()
		tun, err := tunnel.NewTunnelWithSettings([]tunnel.Rule{{ID: ruleID, TargetHost: "127.0.0.1", TargetPort: targetLn.Addr().(*net.TCPAddr).Port}}, tunnel.NewSessionPool(1, nil), settings.Network{})
		if err != nil {
			t.Fatal(err)
		}
		tun.AddSession("primary", p)
		if p.official != nil {
			p.official.OnFrame(tun.UseOfficialMapping(p.official.SendFrame, controlling))
		}
		return tun
	}
	controllerTunnel := makeTunnel(controller, true)
	controlledTunnel := makeTunnel(controlled, false)
	defer controllerTunnel.Stop()
	defer controlledTunnel.Stop()

	if err := controllerTunnel.Start(); err != nil {
		t.Fatalf("start controller tunnel: %v", err)
	}
	if err := controlledTunnel.Start(); err != nil {
		t.Fatalf("start controlled tunnel: %v", err)
	}
	listenerAddr, err := controllerTunnel.ListenerAddr(ruleID)
	if err != nil {
		t.Fatalf("controller listener addr: %v", err)
	}
	reverseListenerAddr, err := controlledTunnel.ListenerAddr(ruleID)
	if err != nil {
		t.Fatalf("controlled listener addr: %v", err)
	}

	echoes := make(chan string, 2)
	go echoThroughTunnel(t, listenerAddr.String(), "controller-to-controlled", !official, echoes)
	go echoThroughTunnel(t, reverseListenerAddr.String(), "controlled-to-controller", !official, echoes)

	for range 2 {
		select {
		case echo := <-echoes:
			switch echo {
			case "controller-to-controlled", "controlled-to-controller":
			default:
				t.Fatalf("unexpected echo %q", echo)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timeout waiting for bidirectional tunnel echoes")
		}
	}

	for _, endpoint := range []*Peer{controller, controlled} {
		endpoint.mu.Lock()
		start, selected, secured := endpoint.transportStarted, endpoint.iceSelected, endpoint.dtlsConnected
		endpoint.mu.Unlock()
		if start.IsZero() || selected.Before(start) || secured.Before(selected) {
			t.Fatalf("missing or unordered startup milestones: start=%v ice=%v dtls=%v", start, selected, secured)
		}
		stats := endpoint.ConnectionStats()
		wantQUIC := controllerQUIC && controlledQUIC && !official
		if wantQUIC {
			if stats.TCPProtocol != "quic" || stats.QUIC == nil || stats.QUIC.BytesSent == 0 || stats.QUIC.BytesReceived == 0 {
				t.Fatalf("missing negotiated QUIC traffic: %+v", stats)
			}
		} else if stats.TCPProtocol != "sctp" || stats.QUIC != nil {
			t.Fatalf("expected SCTP: %+v", stats)
		}
		if stats.BytesSent == 0 || stats.BytesReceived == 0 || stats.LocalAddr == "" || stats.RemoteAddr == "" {
			t.Fatalf("missing selected ICE pair telemetry after bidirectional echo: %+v", stats)
		}
		if stats.SCTP == nil || stats.SCTP.CongestionWindowBytes == 0 {
			t.Fatalf("missing established SCTP congestion window: %+v", stats.SCTP)
		}
	}

	// Only the denied connection is closed. The same peer can immediately
	// carry an allowed connection without another signaling handshake.
	controlledTunnel.SetSecurityPolicy(tunnel.SecurityPolicy{AllowedPorts: map[int]bool{}})
	rejected, err := net.DialTimeout("tcp", listenerAddr.String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = rejected.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = rejected.Write([]byte("denied"))
	var one [1]byte
	_, err = rejected.Read(one[:])
	rejected.Close()
	if err == nil {
		t.Fatal("denied connection returned data")
	}
	if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatal("rejected connection timed out instead of closing")
	}
	controlledTunnel.SetSecurityPolicy(tunnel.SecurityPolicy{})
	echoThroughTunnel(t, listenerAddr.String(), "allowed again", !official, echoes)
	if got := <-echoes; got != "allowed again" {
		t.Fatalf("after rejection: %q", got)
	}

	if official {
		body := strings.Repeat("ack window", 560000)
		echoThroughTunnel(t, listenerAddr.String(), body, false, echoes)
		if got := <-echoes; got != body {
			t.Fatalf("official multi-window transfer: got %d bytes, want %d", len(got), len(body))
		}
		// FILE forwarding can work even when the CONTROL handshake stalls.
		// Expect three greetings, the echo and sync, plus both replies.
		joiningChannels.mu.Lock()
		dc := joiningChannels.channels[officialControl].(*datachannel.DataChannel)
		joiningChannels.mu.Unlock()
		deadline := time.Now().Add(2 * time.Second)
		for dc.MessagesReceived() < 2 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if sent, received := dc.MessagesSent(), dc.MessagesReceived(); sent != 5 || received != 2 {
			t.Fatalf("CONTROL handshake and connect_type_sync: sent %d, received %d", sent, received)
		}
	} else {
		if err := controller.SendControl([]byte("control-test")); err != nil {
			t.Fatal(err)
		}
		controlReply := make(chan string, 1)
		controlled.OnControlMessage(func(data []byte) { controlReply <- string(data) })
		select {
		case got := <-controlReply:
			if got != "control-test" {
				t.Fatalf("control payload %q", got)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("lost early control message")
		}
	}

	routedToController := false
	routedCandidateToController := false
	for _, frame := range fake.ControlledSOACFrames() {
		if strings.Contains(frame, `"client_id":"controller-client"`) &&
			strings.Contains(frame, `"type":"answer"`) {
			routedToController = true
		}
		if strings.Contains(frame, `"client_id":"controller-client"`) &&
			strings.Contains(frame, `"type":"candidate"`) {
			routedCandidateToController = true
		}
	}
	if !routedToController {
		t.Fatal("controlled answer was not routed with controller client_id")
	}
	if !routedCandidateToController {
		t.Fatal("controlled candidate was not routed with controller client_id")
	}
	events := fake.ControllerEvents()
	wantEvents := []string{"refresh_reconnect_key", "control"}
	if len(events) != len(wantEvents) {
		t.Fatalf("controller event order = %v, want %v", events, wantEvents)
	}
	for i, event := range wantEvents {
		if events[i] != event {
			t.Fatalf("controller event order = %v, want %v", events, wantEvents)
		}
	}
}

func echoThroughTunnel(t *testing.T, address, payload string, halfClose bool, result chan<- string) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		select {
		case result <- "dial error: " + err.Error():
		default:
		}
		return
	}
	defer conn.Close()

	if _, err := conn.Write([]byte(payload)); err != nil {
		select {
		case result <- "write error: " + err.Error():
		default:
		}
		return
	}
	if halfClose {
		if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
			result <- err.Error()
			return
		}
	}
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	buf := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, buf); err != nil {
		select {
		case result <- "read error: " + err.Error():
		default:
		}
		return
	}
	result <- string(buf)
}
