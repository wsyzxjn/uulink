package peer

import (
	"context"
	"errors"
	"math/bits"
	"os"
	"time"

	"github.com/pion/datachannel"
	"github.com/pion/stun/v3"
)

type PathProbeStats struct {
	Samples  uint64  `json:"samples"`
	Timeouts uint64  `json:"timeouts"`
	RTTMs    float64 `json:"last_rtt_ms,omitempty"`
}

const probeTimeout = 2 * time.Second

func (s PathProbeStats) degraded() bool {
	return s.Samples >= probeDegradedMinCount && float64(s.Timeouts)/float64(s.Samples) >= probeDegradedTimeout
}

// Hold p.mu. Keep lifetime counters for telemetry, but old samples must
// not mask a recent outage or prevent a recovered path from being used.
func (p *Peer) recentProbe() PathProbeStats {
	return PathProbeStats{
		Samples:  min(p.pathProbe.Samples, 16),
		Timeouts: uint64(bits.OnesCount16(p.probeMisses)),
		RTTMs:    p.pathProbe.RTTMs,
	}
}

func answerPathProbes(ch datachannel.ReadWriteCloserDeadliner) {
	var buf [20]byte
	for {
		size, text, err := ch.ReadDataChannel(buf[:])
		if err != nil || text {
			return
		}
		request := stun.Message{Raw: buf[:size]}
		if request.Decode() != nil || request.Type != stun.BindingRequest {
			return
		}
		response, err := stun.Build(stun.BindingSuccess, stun.NewTransactionIDSetter(request.TransactionID))
		if err != nil {
			return
		}
		_ = ch.SetWriteDeadline(time.Now().Add(probeTimeout))
		if _, err := ch.Write(response.Raw); err != nil {
			return
		}
	}
}

func (p *Peer) probePath() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(p.network.TransportTimeoutSeconds)*time.Second)
	ch, err := p.openDatagrams(ctx, "probe", "")
	cancel()
	if err != nil {
		return
	}
	defer ch.Close()
	ticker := time.NewTicker(time.Duration(p.network.PathProbeIntervalSeconds) * time.Second)
	defer ticker.Stop()
	for {
		start := time.Now()
		err := exchangeProbe(ch, start.Add(probeTimeout))
		if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
			return
		}
		p.mu.Lock()
		p.pathProbe.Samples++
		p.probeMisses <<= 1
		if err != nil {
			p.probeMisses |= 1
			p.pathProbe.Timeouts++
		} else {
			p.pathProbe.RTTMs = time.Since(start).Seconds() * 1000
		}
		p.mu.Unlock()
		select {
		case <-p.statsDone:
			return
		case <-ticker.C:
		}
	}
}

func exchangeProbe(ch datachannel.ReadWriteCloserDeadliner, deadline time.Time) error {
	request, err := stun.Build(stun.TransactionID, stun.BindingRequest)
	if err != nil {
		return err
	}
	_ = ch.SetWriteDeadline(deadline)
	_ = ch.SetReadDeadline(deadline)
	if _, err := ch.Write(request.Raw); err != nil {
		return err
	}
	var buf [20]byte
	for {
		size, text, err := ch.ReadDataChannel(buf[:])
		if err != nil {
			return err
		}
		reply := stun.Message{Raw: buf[:size]}
		if !text && reply.Decode() == nil && reply.Type == stun.BindingSuccess && reply.TransactionID == request.TransactionID {
			return nil
		}
	}
}
