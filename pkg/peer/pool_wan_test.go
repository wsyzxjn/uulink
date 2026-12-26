//go:build uulink_quic && integration

package peer

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/wsyzxjn/uulink/pkg/settings"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

// Hold two quiet sockets on the first path and a download on each other
// path. Compare automatic short requests under separate and shared queues.
func TestWANPoolPressure(t *testing.T) {
	if os.Getenv("UULINK_WAN_BENCH") != "1" {
		t.Skip("set UULINK_WAN_BENCH=1")
	}
	for _, tc := range []struct {
		name        string
		shared      bool
		restoreMbps float64
	}{
		{name: "shared=false"},
		{name: "shared=true", shared: true},
		{name: "recovery", shared: true, restoreMbps: 100},
	} {
		t.Run(tc.name, func(t *testing.T) { measurePoolPressure(t, tc.shared, tc.restoreMbps) })
	}
}

func measurePoolPressure(t *testing.T, shared bool, restoreMbps float64) {
	chunk := make([]byte, 32<<10)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/small" {
			_, _ = io.WriteString(w, "ok")
			return
		}
		for {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer target.Close()
	port := target.Listener.Addr().(*net.TCPAddr).Port
	n := settings.Defaults()
	var rules []tunnel.Rule
	for slot := 0; slot <= 4; slot++ {
		rules = append(rules, tunnel.Rule{ID: fmt.Sprint(slot), TargetHost: "127.0.0.1", TargetPort: port, SessionSlot: slot})
	}
	lp, rp := tunnel.NewSessionPool(4, nil), tunnel.NewSessionPool(4, nil)
	local, err := tunnel.NewTunnelWithSettings(rules, lp, n)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Stop()
	remote, err := tunnel.NewTunnelWithSettings(nil, rp, n)
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Stop()
	prof := wanProfile{oneWayDelay: 20 * time.Millisecond, rateMbps: 15}
	common := newWANLink(prof, 100)
	for i := range 4 {
		a, z := newWANLink(prof, uint64(2*i)), newWANLink(prof, uint64(2*i+1))
		if shared {
			z = common
		}
		left, right := localWANPeerPair(t, n, a, z)
		a.setImpairActive(true)
		z.setImpairActive(true)
		local.AddSession(fmt.Sprint(i), left)
		remote.AddSession(fmt.Sprint(i), right)
	}
	if err := local.Start(); err != nil {
		t.Fatal(err)
	}
	addr := func(id int) string {
		a, err := local.ListenerAddr(fmt.Sprint(id))
		if err != nil {
			t.Fatal(err)
		}
		return a.String()
	}
	for range 2 {
		c, err := net.Dial("tcp", addr(1))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const bulkFlows = 3
	ended := make(chan error, bulkFlows)
	for i := 2; i <= 1+bulkFlows; i++ {
		req, err := http.NewRequestWithContext(ctx, "GET", "http://"+addr(i)+"/bulk", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			defer resp.Body.Close()
			n, err := io.Copy(io.Discard, resp.Body)
			ended <- fmt.Errorf("bulk download on slot %d ended after %d bytes: %v", i, n, err)
		}()
	}
	probe := &http.Client{Transport: client.Transport, Timeout: 3 * time.Second}
	url := "http://" + addr(0) + "/small"
	request := func() time.Duration {
		t.Helper()
		ts := time.Now()
		resp, err := probe.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || !bytes.Equal(b, []byte("ok")) {
			t.Fatalf("probe response %q: %v", b, err)
		}
		return time.Since(ts)
	}
	if restoreMbps > 0 {
		// Keep the same streams open so a reconnect can't reset the budget.
		time.Sleep(6 * time.Second)
		common.mu.Lock()
		common.profile.rateMbps = restoreMbps
		common.mu.Unlock()
		for second := 1; second <= 18; second++ {
			before := local.Stats().BytesReceived
			start := time.Now()
			var latency []time.Duration
			for time.Since(start) < time.Second {
				latency = append(latency, request())
			}
			goodput := float64(local.Stats().BytesReceived-before) * 8e-6 / time.Since(start).Seconds()
			slices.Sort(latency)
			t.Logf("recovery second=%d forwarded=%.2f Mbps budget=%.2f Mbps p95=%v", second, goodput,
				float64(rp.SendLimit())*8e-6, latency[(len(latency)*95+99)/100-1])
		}
	} else {
		time.Sleep(2 * time.Second)
	}
	before := local.Stats().BytesReceived
	started := time.Now()
	var samples []time.Duration
	for range 120 {
		samples = append(samples, request())
	}
	elapsed := time.Since(started)
	after := local.Stats().BytesReceived
	select {
	case err := <-ended:
		t.Fatal(err)
	default:
	}
	slices.Sort(samples)
	t.Logf("shared=%t samples=%d p50=%v p95=%v forwarded=%.2f Mbps", shared, len(samples), samples[(len(samples)-1)/2], samples[(len(samples)*95+99)/100-1], float64(after-before)*8/elapsed.Seconds()/1e6)
}
