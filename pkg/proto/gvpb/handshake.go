package gvpb

import "encoding/binary"

// DefaultCapabilities encodes the negotiated feature schema observed in the
// compatible official client. Unknown enum meanings remain documented by field
// number instead of being misrepresented as host hardware capabilities.
func DefaultCapabilities() []byte {
	var out []byte
	for _, field := range [][2]uint64{{1, 6}, {2, 2}, {3, 1}, {4, 2}, {6, 2}, {7, 2}, {8, 2}, {9, 1}} {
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
