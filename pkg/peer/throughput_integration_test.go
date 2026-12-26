//go:build integration

package peer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/datachannel"
	"github.com/pion/webrtc/v4"
	"github.com/wsyzxjn/uulink/pkg/logging"
	"github.com/wsyzxjn/uulink/pkg/settings"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

// BenchmarkLoopbackTunnel measures verified TCP echo traffic through the real
// tunnel, native data channels and Pion stack. It excludes connection setup and
// uses direct local ICE candidates; it does not measure a WAN or TURN relay.
func BenchmarkLoopbackTunnel(b *testing.B) {
	level := logging.CurrentLevel()
	logging.SetLevel(logging.LevelWarn)
	b.Cleanup(func() { logging.SetLevel(level) })
	for _, streams := range []int{1, 4} {
		b.Run(fmt.Sprintf("streams=%d", streams), func(b *testing.B) {
			b.StopTimer()
			addr := loopbackTunnel(b)
			conns := make([]net.Conn, streams)
			payload := make([]byte, 256<<10)
			for i := range payload {
				payload[i] = byte(i * 31)
			}
			for i := range conns {
				conn, err := net.DialTimeout("tcp", addr, time.Second)
				if err != nil {
					b.Fatal(err)
				}
				b.Cleanup(func() { _ = conn.Close() })
				_ = conn.SetDeadline(time.Now().Add(5 * time.Minute))
				conns[i] = conn
				if _, err := conn.Write([]byte("warmup")); err != nil {
					b.Fatal(err)
				}
				warmup := make([]byte, 6)
				if _, err := io.ReadFull(conn, warmup); err != nil || string(warmup) != "warmup" {
					b.Fatalf("warmup = %q, err=%v", warmup, err)
				}
			}
			b.SetBytes(int64(streams * len(payload)))
			b.ReportAllocs()
			errors := make(chan error, streams)
			var wg sync.WaitGroup
			b.ResetTimer()
			b.StartTimer()
			for _, conn := range conns {
				wg.Add(1)
				go func() {
					defer wg.Done()
					received := make([]byte, len(payload))
					for range b.N {
						if _, err := conn.Write(payload); err != nil {
							errors <- err
							return
						}
						if _, err := io.ReadFull(conn, received); err != nil {
							errors <- err
							return
						}
						if !bytes.Equal(received, payload) {
							errors <- fmt.Errorf("echo payload mismatch")
							return
						}
					}
				}()
			}
			wg.Wait()
			b.StopTimer()
			close(errors)
			for err := range errors {
				b.Fatal(err)
			}
		})
	}
}

func BenchmarkLoopbackShortConnection(b *testing.B) {
	addr := loopbackTunnel(b)
	payload := bytes.Repeat([]byte("x"), 1024)
	echo := make([]byte, len(payload))
	shortEcho := func() {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			b.Fatal(err)
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			b.Fatal(err)
		}
		if _, err := conn.Write(payload); err != nil {
			b.Fatal(err)
		}
		if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
			b.Fatal(err)
		}
		if _, err := io.ReadFull(conn, echo); err != nil || !bytes.Equal(payload, echo) {
			b.Fatalf("incorrect echo: %v", err)
		}
		if _, err := conn.Read(echo[:1]); err != io.EOF {
			b.Fatalf("expected EOF after echo, got %v", err)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		shortEcho()
	}
}

func BenchmarkDownlink(b *testing.B) {
	network := settings.Defaults()
	network.UDPBufferBytes = 16 << 20
	network.SCTPReceiveBufferBytes = 16 << 20
	network.SCTPMinCwndBytes = 512 << 10
	if value := os.Getenv("UULINK_BENCH_CA_STEP_BYTES"); value != "" {
		step, err := strconv.Atoi(value)
		if err != nil {
			b.Fatal(err)
		}
		network.SCTPCwndCAStepBytes = step
	}
	network, err := network.Resolve()
	if err != nil {
		b.Fatal(err)
	}
	payload := make([]byte, 8<<20)
	for index := range payload {
		payload[index] = byte(index*31 + index/251)
	}
	expected := sha256.Sum256(payload)
	addr := loopbackTunnelTo(b, network, func(conn net.Conn) {
		var request [1]byte
		if _, err := io.ReadFull(conn, request[:]); err == nil {
			_, _ = conn.Write(payload)
		}
	})
	b.SetBytes(int64(len(payload)))
	b.ResetTimer()
	for range b.N {
		conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
		if err != nil {
			b.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(90 * time.Second))
		if _, err = conn.Write([]byte{1}); err != nil {
			conn.Close()
			b.Fatal(err)
		}
		digest := sha256.New()
		size, err := io.Copy(digest, conn)
		conn.Close()
		if err != nil || size != int64(len(payload)) || !bytes.Equal(digest.Sum(nil), expected[:]) {
			b.Fatalf("downlink body: %d bytes, digest %x, err %v", size, digest.Sum(nil), err)
		}
	}
}

func loopbackTunnel(t testing.TB) string {
	t.Helper()
	return loopbackTunnelTo(t, settings.Defaults(), func(conn net.Conn) {
		_, _ = io.Copy(conn, conn)
	})
}

func loopbackTunnelTo(t testing.TB, network settings.Network, serve func(net.Conn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				serve(conn)
			}()
		}
	}()
	a, z := localPeerPair(t, network)
	rule := tunnel.Rule{ID: "1", TargetHost: "127.0.0.1", TargetPort: ln.Addr().(*net.TCPAddr).Port}
	tunA, err := tunnel.NewTunnelWithSettings([]tunnel.Rule{rule}, tunnel.NewSessionPool(1, nil), network)
	if err != nil {
		t.Fatal(err)
	}
	tunZ, err := tunnel.NewTunnelWithSettings(nil, tunnel.NewSessionPool(1, nil), network)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tunA.Stop)
	t.Cleanup(tunZ.Stop)
	tunA.AddSession("primary", a)
	tunZ.AddSession("primary", z)
	if err := tunA.Start(); err != nil {
		t.Fatal(err)
	}
	addr, err := tunA.ListenerAddr("1")
	if err != nil {
		t.Fatal(err)
	}
	return addr.String()
}

func TestHalfClosedTunnelKeepsTransferringUntilIdle(t *testing.T) {
	network := settings.Defaults()
	network.HalfCloseTimeoutSeconds = 1
	payload := []byte("response")
	release := make(chan struct{})
	defer close(release)
	addr := loopbackTunnelTo(t, network, func(conn net.Conn) {
		if _, err := io.Copy(io.Discard, conn); err != nil {
			return
		}
		for index := range payload {
			if index > 0 {
				time.Sleep(200 * time.Millisecond)
			}
			if _, err := conn.Write(payload[index : index+1]); err != nil {
				return
			}
		}
		<-release
	})
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(6 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("response after half-close = %q, err = %v", got, err)
	}
	if _, err := conn.Read(got[:1]); err != io.EOF {
		t.Fatalf("idle half-closed connection: expected EOF, got %v", err)
	}
}

func localPeerPair(t testing.TB, network settings.Network) (*Peer, *Peer) {
	t.Helper()
	makePeer := func() *Peer {
		pc, err := newWebRTCAPI(network).NewPeerConnection(webrtc.Configuration{})
		if err != nil {
			t.Fatal(err)
		}
		p := newPeer(nil, network)
		p.pc = pc
		pc.OnDataChannel(p.acceptDataChannel)
		t.Cleanup(func() { _ = p.Close() })
		return p
	}
	a, z := makePeer(), makePeer()
	control, err := a.pc.CreateDataChannel("control", nil)
	if err != nil {
		t.Fatal(err)
	}
	a.attachControl(control)
	negotiate := func(src, dst *Peer, description webrtc.SessionDescription) {
		from, to := src.pc, dst.pc
		gathered := webrtc.GatheringCompletePromise(from)
		if err := from.SetLocalDescription(description); err != nil {
			t.Fatal(err)
		}
		select {
		case <-gathered:
		case <-time.After(10 * time.Second):
			t.Fatal("ICE gathering timeout")
		}
		local := *from.LocalDescription()
		local.SDP = src.wireSDP(local.SDP, from.RemoteDescription())
		if err := to.SetRemoteDescription(local); err != nil {
			t.Fatal(err)
		}
	}
	offer, err := a.pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	negotiate(a, z, offer)
	answer, err := z.pc.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	negotiate(z, a, answer)
	for _, peer := range []*Peer{a, z} {
		select {
		case <-peer.ControlReady():
		case <-time.After(10 * time.Second):
			t.Fatal("control channel readiness timeout")
		}
	}
	return a, z
}

type failFirstOpen struct {
	*Peer
	attempts *atomic.Int32
}

func (p *failFirstOpen) OpenTCP(ctx context.Context) (datachannel.ReadWriteCloserDeadliner, error) {
	if p.attempts.Add(1) == 1 {
		_ = p.Close()
	}
	return p.Peer.OpenTCP(ctx)
}

func TestRetryBeforeTargetUsesAnotherLivePeer(t *testing.T) {
	var attempts, requests atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		// Read the entire POST before committing an HTTP/1 response. A write
		// may cause net/http to consume the unread part of the request body.
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("request body: %v", err)
			return
		}
		if _, err := w.Write(data); err != nil {
			t.Errorf("echo body: %v", err)
		}
	}))
	defer target.Close()
	n := settings.Defaults()
	rule := tunnel.Rule{ID: "1", TargetHost: "127.0.0.1", TargetPort: target.Listener.Addr().(*net.TCPAddr).Port}
	local, err := tunnel.NewTunnelWithSettings([]tunnel.Rule{rule}, tunnel.NewSessionPool(2, nil), n)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Stop()
	remote, err := tunnel.NewTunnelWithSettings(nil, tunnel.NewSessionPool(2, nil), n)
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Stop()
	for _, id := range []string{"a", "b"} {
		l, r := localPeerPair(t, n)
		local.AddSession(id, &failFirstOpen{Peer: l, attempts: &attempts})
		remote.AddSession(id, r)
	}
	if err := local.Start(); err != nil {
		t.Fatal(err)
	}
	addr, err := local.ListenerAddr(rule.ID)
	if err != nil {
		t.Fatal(err)
	}
	client := http.Client{Timeout: 5 * time.Second}
	body := bytes.Repeat([]byte("write once"), 1024)
	resp, err := client.Post("http://"+addr.String(), "application/octet-stream", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil || !bytes.Equal(out, body) || attempts.Load() != 2 || requests.Load() != 1 {
		t.Fatalf("read=%v status=%d bytes=%d/%d opens=%d requests=%d", err, resp.StatusCode, len(out), len(body), attempts.Load(), requests.Load())
	}
}

// Two TCP connections use two actual WebRTC sessions. Removing one session
// must release its socket without affecting the other stream or new accepts.
func TestPooledChannelsSurviveSessionRemoval(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	network := settings.Defaults()
	pool := tunnel.NewSessionPool(2, nil)
	rules := []tunnel.Rule{{ID: "1", TargetHost: "127.0.0.1", TargetPort: listener.Addr().(*net.TCPAddr).Port}}
	local, err := tunnel.NewTunnelWithSettings(rules, pool, network)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Stop()
	remote, err := tunnel.NewTunnelWithSettings(nil, tunnel.NewSessionPool(2, nil), network)
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Stop()
	for _, id := range []string{"first", "second"} {
		a, b := localPeerPair(t, network)
		local.AddSession(id, a)
		remote.AddSession(id, b)
	}
	if err := local.Start(); err != nil {
		t.Fatal(err)
	}
	addr, err := local.ListenerAddr("1")
	if err != nil {
		t.Fatal(err)
	}
	open := func() net.Conn {
		t.Helper()
		c, err := net.DialTimeout("tcp", addr.String(), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		return c
	}
	echo := func(c net.Conn, data []byte) {
		t.Helper()
		if _, err := c.Write(data); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, len(data))
		if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, data) {
			t.Fatalf("echo mismatch (%d bytes): %v", len(data), err)
		}
	}
	first := open()
	echo(first, []byte("first"))
	second := open()
	echo(second, []byte("second"))
	pool.RemoveSession("first")
	_ = first.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, err = first.Read(make([]byte, 1))
	if err == nil {
		t.Fatal("removed session kept its TCP connection")
	}
	if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatal("removed session left the TCP socket open")
	}
	// A multi-message response, large enough to exercise the SCTP window.
	echo(second, bytes.Repeat([]byte("healthy"), 64<<10))
	echo(open(), []byte("new connection"))
}

// Aborting active bulk downloads mid-flight must not pin the SCTP association
// receiver window at zero or block subsequent DataChannel opens on the session.
func TestAbortedBulkDownloadDoesNotDeadlockSCTP(t *testing.T) {
	blastLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer blastLn.Close()
	chunk := bytes.Repeat([]byte("B"), 64<<10)
	go func() {
		for {
			conn, err := blastLn.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				for {
					if _, err := conn.Write(chunk); err != nil {
						return
					}
				}
			}()
		}
	}()
	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echoLn.Close()
	go func() {
		for {
			conn, err := echoLn.Accept()
			if err != nil {
				return
			}
			go func() { defer conn.Close(); _, _ = io.Copy(conn, conn) }()
		}
	}()

	network := settings.Defaults()
	network.SCTPReceiveBufferBytes = 256 << 10
	localPeer, remotePeer := localPeerPair(t, network)
	rules := []tunnel.Rule{
		{ID: "blast", TargetHost: "127.0.0.1", TargetPort: blastLn.Addr().(*net.TCPAddr).Port},
		{ID: "echo", TargetHost: "127.0.0.1", TargetPort: echoLn.Addr().(*net.TCPAddr).Port},
	}
	local, err := tunnel.NewTunnelWithSettings(rules, tunnel.NewSessionPool(1, nil), network)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Stop()
	remote, err := tunnel.NewTunnelWithSettings(nil, tunnel.NewSessionPool(1, nil), network)
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Stop()
	local.AddSession("primary", localPeer)
	remote.AddSession("primary", remotePeer)
	if err := local.Start(); err != nil {
		t.Fatal(err)
	}
	blastAddr, err := local.ListenerAddr("blast")
	if err != nil {
		t.Fatal(err)
	}
	echoAddr, err := local.ListenerAddr("echo")
	if err != nil {
		t.Fatal(err)
	}

	for idx := range 8 {
		conn, err := net.DialTimeout("tcp", blastAddr.String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 32<<10)
		if _, err := io.ReadFull(conn, buf); err != nil {
			t.Fatalf("read initial bulk chunk: %v", err)
		}
		if idx%2 == 1 {
			_ = conn.(*net.TCPConn).CloseWrite()
			time.Sleep(10 * time.Millisecond)
		}
		_ = conn.(*net.TCPConn).SetLinger(0)
		_ = conn.Close()
	}

	for idx := range 8 {
		conn, err := net.DialTimeout("tcp", echoAddr.String(), 2*time.Second)
		if err != nil {
			t.Fatalf("dial echo %d: %v", idx, err)
		}
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		msg := []byte(fmt.Sprintf("after-abort-%d", idx))
		if _, err := conn.Write(msg); err != nil {
			_ = conn.Close()
			t.Fatalf("write echo %d: %v", idx, err)
		}
		got := make([]byte, len(msg))
		if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, msg) {
			_ = conn.Close()
			t.Fatalf("read echo %d: got=%q err=%v", idx, got, err)
		}
		_ = conn.Close()
	}
}
