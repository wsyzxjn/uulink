package peer

import (
	"bytes"
	"testing"
	"time"

	"github.com/pion/datachannel"
)

type capturedFileMessage struct {
	datachannel.ReadWriteCloserDeadliner
	data []byte
	text bool
}

func (m *capturedFileMessage) SetWriteDeadline(time.Time) error { return nil }

func (m *capturedFileMessage) WriteDataChannel(data []byte, text bool) (int, error) {
	m.data, m.text = bytes.Clone(data), text
	return len(data), nil
}

func TestOfficialFileChannelPreservesHistoricalMessageType(t *testing.T) {
	channels := NewOfficialChannels(time.Second)
	record := &capturedFileMessage{}
	channels.channels[officialFile] = record
	raw := []byte{0x08, 0x01, 0xda, 0x01, 0xff}
	if err := channels.SendFrame(raw); err != nil || !record.text || !bytes.Equal(record.data, raw) {
		t.Fatalf("file message: text=%t bytes=%x error=%v", record.text, record.data, err)
	}
}
