package gvpb

import (
	"encoding/binary"
	"strconv"
)

// DefaultCapabilities encodes the negotiated feature schema observed in the
// compatible official client. Unknown enum meanings remain documented by field
// number instead of being misrepresented as host hardware capabilities.
func DefaultCapabilities() []byte {
	return encodeCapabilities([][2]uint64{{1, 6}, {2, 2}, {3, 1}, {4, 2}, {6, 2}, {7, 2}, {8, 2}, {9, 1}})
}

// ControlledCapabilities is the feature set that the macOS 4.54.0 controlled
// client returns in its control echo.
func ControlledCapabilities() []byte {
	return encodeCapabilities([][2]uint64{{1, 4}, {2, 2}, {3, 2}, {4, 1}, {5, 1}, {6, 2}, {7, 2}, {8, 3}, {9, 1}})
}

func encodeCapabilities(fields [][2]uint64) []byte {
	var out []byte
	for _, field := range fields {
		out = appendFieldVarint(out, field[0], field[1])
	}
	return out
}

// ConnectOptions builds the compatibility profile from protobuf fields. The
// media options retain the captured defaults because these fields also appear
// on data-only connections; changing their semantics needs upstream evidence.
// Identified device/version fields and feature overrides are supplied per peer.
// Field 8 remains 4: its meaning is not established, so it is not inferred from GOOS.
func ConnectOptions(deviceID, version string, capabilities []byte) []byte {
	if capabilities == nil {
		capabilities = DefaultCapabilities()
	}
	resolution := appendFieldVarint(nil, 1, 5120)
	resolution = appendFieldVarint(resolution, 2, 2880)
	video := appendFieldVarint(nil, 1, 2)
	video = appendFieldVarint(video, 2, 6)
	video = appendFieldVarint(video, 4, 1)
	video = appendFieldBytes(video, 5, resolution)
	video = appendFieldBytes(video, 6, nil)
	video = appendFieldVarint(video, 7, 1)
	video = appendFieldVarint(video, 8, 30000000)
	video = appendFieldVarint(video, 11, 60)
	out := appendFieldVarint(nil, 1, 1)
	out = appendFieldVarint(out, 2, ^uint64(0))
	out = appendFieldBytes(out, 3, video)
	for _, mode := range [][2]uint64{{2, 1}, {2, 3}, {1, 1}, {1, 3}} {
		codec := appendFieldVarint(nil, 1, 120)
		codec = appendFieldVarint(codec, 2, mode[0])
		codec = appendFieldVarint(codec, 3, 3840)
		codec = appendFieldVarint(codec, 4, 2160)
		codec = appendFieldVarint(codec, 5, mode[1])
		out = appendFieldBytes(out, 4, codec)
	}
	out = appendFieldBytes(out, 6, appendFieldVarint(append([]byte{}, resolution...), 3, 120))
	out = appendFieldBytes(out, 7, resolution)
	out = appendFieldVarint(out, 8, 4)
	out = appendFieldBytes(out, 9, []byte(deviceID))
	out = appendFieldVarint(out, 10, 1)
	out = appendFieldBytes(out, 11, capabilities)
	return appendFieldBytes(out, 12, []byte(version))
}

func appendFieldVarint(b []byte, field, value uint64) []byte {
	return binary.AppendUvarint(binary.AppendUvarint(b, field<<3), value)
}

func appendFieldBytes(b []byte, field uint64, value []byte) []byte {
	b = binary.AppendUvarint(b, field<<3|2)
	b = binary.AppendUvarint(b, uint64(len(value)))
	return append(b, value...)
}

func ControlHandshake(seq, timestamp uint64, capabilities []byte) []byte {
	if capabilities == nil {
		capabilities = DefaultCapabilities()
	}
	var out []byte
	if seq != 0 {
		out = appendFieldVarint(out, 1, seq)
	}
	out = appendFieldVarint(out, 2, timestamp)
	return appendFieldBytes(out, 3, appendFieldBytes(nil, 4, capabilities))
}

func TextHandshake(seq, timestamp uint64) []byte {
	out := appendFieldVarint(nil, 1, seq)
	out = appendFieldVarint(out, 2, timestamp)
	return appendFieldBytes(out, 13, appendFieldBytes(nil, 1, []byte{1, 2}))
}

func ControlEcho(data []byte, seq, timestamp uint64) []byte {
	return controlReply(data, seq, timestamp, false)
}

// ControlHandshakeReply also accepts the controller's initial greeting, which
// omits the action field. A controller itself only answers action 1.
func ControlHandshakeReply(data []byte, seq, timestamp uint64) []byte {
	return controlReply(data, seq, timestamp, true)
}

func controlReply(data []byte, seq, timestamp uint64, acceptGreeting bool) []byte {
	remoteSeq, _ := decodeVarint(wireField(data, 1, 0))
	inner, _, _ := decodeBytesField(wireField(data, 3, 2), 2)
	action, _ := decodeVarint(wireField(inner, 1, 0))
	flags, _, _ := decodeBytesField(wireField(inner, 4, 2), 2)
	validAction := action == 1 || (acceptGreeting && action == 0)
	if remoteSeq == 0 || len(flags) == 0 || !validAction {
		return nil
	}
	args := strconv.AppendUint([]byte(`{"seq":`), remoteSeq, 10)
	response := appendFieldVarint(nil, 1, 1)
	response = appendFieldBytes(response, 2, append(args, '}'))
	response = appendFieldBytes(response, 4, ControlledCapabilities())
	header := appendFieldVarint(nil, 1, seq)
	header = appendFieldVarint(header, 2, timestamp)
	return appendFieldBytes(header, 3, response)
}

const (
	messageRPCRequest       = 21
	messageRPCResponse      = 22
	requestConnectTypeSync  = 35
	responseConnectTypeSync = 32
	connectTypePortMapping  = 9
)

// ConnectTypeSync tells a controlled client that this connection carries port
// mappings. Official clients support the request from version 4.54.0.
func ConnectTypeSync(requestID, seq, timestamp uint64) []byte {
	request := appendFieldBytes(nil, 1, appendFieldVarint(nil, 1, requestID))
	request = appendFieldBytes(request, requestConnectTypeSync, appendFieldVarint(nil, 1, connectTypePortMapping))
	return rpcMessage(messageRPCRequest, seq, timestamp, request)
}

// ConnectTypeSyncReply acknowledges a connect_type_sync request. It returns nil
// for any other control message. An empty response body means error_code 0.
func ConnectTypeSyncReply(data []byte, seq, timestamp uint64) []byte {
	request, _, _ := decodeBytesField(wireField(data, messageRPCRequest, 2), 2)
	header, _, err := decodeBytesField(wireField(request, 1, 2), 2)
	if err != nil || wireField(request, requestConnectTypeSync, 2) == nil {
		return nil
	}
	response := appendFieldBytes(nil, 1, header)
	response = appendFieldBytes(response, responseConnectTypeSync, nil)
	return rpcMessage(messageRPCResponse, seq, timestamp, response)
}

func rpcMessage(field, seq, timestamp uint64, body []byte) []byte {
	out := appendFieldVarint(nil, 1, seq)
	out = appendFieldVarint(out, 2, timestamp)
	return appendFieldBytes(out, field, body)
}

func wireField(data []byte, field, wire uint64) []byte {
	for len(data) > 0 {
		tag, count := decodeVarint(data)
		if count == 0 {
			break
		}
		data = data[count:]
		size, err := skipField(data, tag&7)
		if err != nil {
			break
		}
		if tag == field<<3|wire {
			return data[:size]
		}
		data = data[size:]
	}
	return nil
}
