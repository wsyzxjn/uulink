package peer

import (
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/pion/datachannel"
	"github.com/pion/webrtc/v4"
	"github.com/wsyzxjn/uulink/pkg/proto/gvpb"
)

const (
	officialBinary  = "BINARY_DATA_CHANNEL"
	officialControl = "CONTROL_DATA_CHANNEL"
	officialText    = "TEXT_DATA_CHANNEL"
	officialFile    = "FILE_DATA_CHANNEL"
)

type OfficialChannels struct {
	mu           sync.Mutex
	channels     map[string]datachannel.ReadWriteCloserDeadliner
	handler      func([]byte)
	handlerReady chan struct{}
	textReady    chan struct{}
	ready        sync.Once
	writeMu      sync.Mutex
	timeout      time.Duration
}

func NewOfficialChannels(timeout time.Duration) *OfficialChannels {
	return &OfficialChannels{channels: make(map[string]datachannel.ReadWriteCloserDeadliner),
		handlerReady: make(chan struct{}), textReady: make(chan struct{}), timeout: timeout}
}

func (o *OfficialChannels) OnFrame(handler func([]byte)) {
	o.handler = handler
	close(o.handlerReady)
}

func (o *OfficialChannels) SendFrame(frame []byte) error {
	o.mu.Lock()
	file := o.channels[officialFile]
	o.mu.Unlock()
	if file == nil {
		return net.ErrClosed
	}
	o.writeMu.Lock()
	defer o.writeMu.Unlock()
	_ = file.SetWriteDeadline(time.Now().Add(o.timeout))
	_, err := file.WriteDataChannel(frame, true)
	return err
}

func (o *OfficialChannels) open(p *Peer, pc *webrtc.PeerConnection) error {
	for _, label := range []string{officialBinary, officialControl, officialText, officialFile} {
		dc, err := pc.CreateDataChannel(label, nil)
		if err != nil {
			return fmt.Errorf("create %s: %w", label, err)
		}
		o.attach(p, dc, true)
	}
	return nil
}

func (o *OfficialChannels) attach(p *Peer, dc *webrtc.DataChannel, initiator bool) {
	label := dc.Label()
	switch label {
	case officialBinary, officialControl, officialText, officialFile:
	default:
		_ = dc.Close()
		return
	}
	dc.OnOpen(func() {
		channel, err := dc.DetachWithDeadline()
		if err != nil {
			return
		}
		defer channel.Close()
		o.mu.Lock()
		if o.channels[label] != nil {
			o.mu.Unlock()
			return
		}
		o.channels[label] = channel
		if label == officialText {
			close(o.textReady)
		}
		if o.channels[officialControl] != nil && o.channels[officialText] != nil && o.channels[officialFile] != nil {
			o.ready.Do(func() { close(p.controlReady) })
		}
		o.mu.Unlock()
		if label == officialFile {
			defer p.Close()
			select {
			case <-o.handlerReady:
			case <-p.statsDone:
				return
			}
		}
		var seq uint64
		if label == officialControl && initiator {
			for range 3 {
				_ = channel.SetWriteDeadline(time.Now().Add(o.timeout))
				if _, err := channel.Write(gvpb.ControlHandshake(seq, uint64(time.Now().Unix()), p.capability)); err != nil {
					return
				}
				seq++
			}
		}
		buf := make([]byte, 64<<10)
		echoed := false
		for {
			size, text, err := channel.ReadDataChannel(buf)
			if errors.Is(err, io.ErrShortBuffer) && len(buf) < p.network.SCTPReceiveBufferBytes {
				buf = make([]byte, min(len(buf)*2, p.network.SCTPReceiveBufferBytes))
				continue
			}
			if err != nil {
				return
			}
			switch label {
			case officialFile:
				o.handler(buf[:size])
			case officialControl:
				if text || echoed {
					continue
				}
				echoed, err = o.answerControl(p, channel, buf[:size], seq)
				if err != nil {
					return
				}
			}
		}
	})
}

func (o *OfficialChannels) answerControl(p *Peer, control datachannel.ReadWriteCloserDeadliner, request []byte, seq uint64) (bool, error) {
	reply := gvpb.ControlEcho(request, seq, uint64(time.Now().Unix()))
	if reply == nil {
		return false, nil
	}
	_ = control.SetWriteDeadline(time.Now().Add(o.timeout))
	if _, err := control.Write(reply); err != nil {
		return false, err
	}
	select {
	case <-o.textReady:
	case <-p.statsDone:
		return false, net.ErrClosed
	}
	o.mu.Lock()
	text := o.channels[officialText]
	o.mu.Unlock()
	_ = text.SetWriteDeadline(time.Now().Add(o.timeout))
	_, err := text.Write(gvpb.TextHandshake(seq+1, uint64(time.Now().Unix())))
	return true, err
}
