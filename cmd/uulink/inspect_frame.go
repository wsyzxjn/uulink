//go:build experiments

package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/wsyzxjn/uulink/pkg/proto/gvpb"
	"github.com/wsyzxjn/uulink/pkg/tunnel/mixkcp"
)

const pckV2Prefix = "PCK\x02"

type pckSegment struct {
	Command       string `json:"command"`
	FragmentsLeft byte   `json:"frg"`
	Window        uint16 `json:"wnd"`
	Timestamp     uint32 `json:"ts"`
	Sequence      uint32 `json:"sn"`
	Unacked       uint32 `json:"una"`
	PayloadBytes  uint32 `json:"payload_bytes"`
}

func addFrameInspector(debug *command) {
	var format, path string
	debug.sub = append(debug.sub, &command{
		name: "inspect-frame", summary: "Inspect a single captured application message or UDP datagram offline",
		bind: func(flags *flag.FlagSet) {
			flags.StringVar(&format, "format", "auto", "auto, portmap, pck or mixkcp")
			flags.StringVar(&path, "input", "", "path to one raw binary frame")
		},
		run: func(options *globalOptions) error {
			if path == "" {
				return usageErrorf("-input is required")
			}
			file, err := os.Open(path)
			if err != nil {
				return err
			}
			defer file.Close()
			const maxFrameBytes = 1 << 20
			raw, err := io.ReadAll(io.LimitReader(file, maxFrameBytes+1))
			if err != nil {
				return err
			}
			if len(raw) > maxFrameBytes {
				return fmt.Errorf("frame exceeds %d bytes", maxFrameBytes)
			}
			metadata, err := inspectFrame(format, raw)
			if err != nil {
				return err
			}
			return json.NewEncoder(options.stdout).Encode(metadata)
		},
	})
}

func inspectFrame(format string, raw []byte) (map[string]any, error) {
	if format == "auto" {
		format = "portmap"
		if bytes.HasPrefix(raw, []byte(pckV2Prefix)) {
			format = "pck"
		}
	}
	result := map[string]any{"format": format, "frame_bytes": len(raw)}
	switch format {
	case "portmap":
		message, err := gvpb.DecodeMessage(raw)
		if err != nil || message.PortMappingFrame == nil {
			return nil, fmt.Errorf("unrecognized port-mapping message")
		}
		frame := message.PortMappingFrame
		if frame.RuleID == "" || frame.StreamID == "" || frame.SessionID == "" {
			return nil, fmt.Errorf("missing port-mapping identifiers")
		}
		result["type"], result["rule_id"], result["stream_id"] = frame.Type, frame.RuleID, frame.StreamID
		result["sequence"], result["session_id"], result["payload_bytes"] = message.Seq, frame.SessionID, len(frame.Payload)
	case "pck":
		segments, err := inspectPCKSegments(raw)
		if err != nil {
			return nil, err
		}
		result["version"], result["conv"] = raw[3], binary.LittleEndian.Uint32(raw[4:8])
		result["segments"] = segments
	case "mixkcp":
		if len(raw) > 65507 {
			return nil, fmt.Errorf("frame exceeds the experimental UDP payload limit")
		}
		frame, err := mixkcp.ParseFrame(raw)
		if err != nil {
			return nil, err
		}
		result["validation"] = "structural_only"
		result["first_byte"], result["session_header_bytes"], result["payload_bytes"] = frame.Cmd, len(frame.Session), len(frame.Payload)
	default:
		return nil, usageErrorf("unknown frame format %q", format)
	}
	return result, nil
}

func inspectPCKSegments(datagram []byte) ([]pckSegment, error) {
	const header = 28
	commands := [...]string{"PUSH", "ACK", "WASK", "WINS", "PUSH_RETRANSMIT"}
	var segments []pckSegment
	for offset := 0; ; {
		raw := datagram[offset:]
		if len(raw) < header || !bytes.HasPrefix(raw, []byte(pckV2Prefix)) {
			return nil, fmt.Errorf("expected a PCK v2 segment at byte %d", offset)
		}
		if !bytes.Equal(raw[4:8], datagram[4:8]) {
			return nil, fmt.Errorf("PCK conversation ID changes at byte %d", offset)
		}
		cmd := int(raw[8]) - 0x51
		if cmd < 0 || cmd >= len(commands) {
			return nil, fmt.Errorf("unsupported PCK command %#x at byte %d", raw[8], offset)
		}
		length := binary.LittleEndian.Uint32(raw[24:28])
		if uint64(length) > uint64(len(raw)-header) {
			return nil, fmt.Errorf("PCK segment at byte %d declares %d payload bytes, only %d available", offset, length, len(raw)-header)
		}
		segments = append(segments, pckSegment{
			Command:       commands[cmd],
			FragmentsLeft: raw[9],
			Window:        binary.LittleEndian.Uint16(raw[10:12]),
			Timestamp:     binary.LittleEndian.Uint32(raw[12:16]),
			Sequence:      binary.LittleEndian.Uint32(raw[16:20]),
			Unacked:       binary.LittleEndian.Uint32(raw[20:24]),
			PayloadBytes:  length,
		})
		offset += header + int(length)
		if offset == len(datagram) {
			return segments, nil
		}
	}
}
