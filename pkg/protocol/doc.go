// Package protocol is the versioned Culvert wire protocol shared by the client
// and the edge (client.md A7).
//
// Control messages are protobuf (culvert.proto), wrapped in a Control envelope
// and framed with a 4-byte big-endian length. The same framing carries the
// StreamHeader at the start of every edge-opened data stream.
//
// Regenerate culvert.pb.go from the client module root with:
//
//	go run github.com/bufbuild/buf/cmd/buf@latest generate
package protocol

//go:generate sh -c "cd ../.. && go run github.com/bufbuild/buf/cmd/buf@latest generate"
