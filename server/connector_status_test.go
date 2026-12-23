package server

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/itzg/mc-router/mcproto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A handshake frame of 128 bytes or more has a two-byte VarInt length
// prefix. Packet.Length must count both prefix bytes, otherwise the
// connector skips one byte too few of the buffered handshake and the
// leftover byte corrupts the status request that follows it.
func TestConnectorStatusLongHandshake(t *testing.T) {
	longAddress := strings.Repeat("a", 150) + ".example.com"

	routes := NewRoutes(t.Context())
	// No backend and no waker: the predefined asleep status is served.
	routes.CreateMapping(longAddress, "", nil, RouteOptions{AsleepMOTD: "long handshake asleep"})

	c := NewConnector(t.Context(), routes, nil, discardMetricsBuilder{}.BuildConnectorMetrics(), false, false, nil, false)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	go c.acceptConnections(ln, 100, 0)

	conn, err := net.Dial("tcp", ln.Addr().String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	// Send the handshake, status request and ping pipelined in one write,
	// like a real client does.
	var sent bytes.Buffer
	require.NoError(t, writeTestPacket(&sent, mcproto.PacketIdHandshake, func(w io.Writer) {
		_ = mcproto.WriteVarInt(w, int32(mcproto.ProtocolVersion1_21_5))
		_ = mcproto.WriteString(w, longAddress)
		_, _ = w.Write([]byte{0x63, 0xdd}) // port 25565
		_ = mcproto.WriteVarInt(w, int32(mcproto.StateStatus))
	}))
	handshakeBytes := sent.Len()
	require.GreaterOrEqual(t, handshakeBytes, 128, "handshake frame must need a two-byte length prefix")

	require.NoError(t, writeTestPacket(&sent, mcproto.PacketIdStatusRequest, nil))
	const pingTimestamp = int64(0x0102030405060708)
	require.NoError(t, writeTestPacket(&sent, mcproto.PacketIdPingRequest, func(w io.Writer) {
		_ = binary.Write(w, binary.BigEndian, pingTimestamp)
	}))
	_, err = conn.Write(sent.Bytes())
	require.NoError(t, err)

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	reader := bufio.NewReader(conn)

	frame, err := mcproto.ReadFrame(reader, conn.RemoteAddr())
	require.NoError(t, err, "expected a status response")
	payload := bytes.NewReader(frame.Payload)
	packetID, err := mcproto.ReadVarInt(payload)
	require.NoError(t, err)
	assert.Equal(t, mcproto.PacketIdStatusResponse, packetID)
	jsonStr, err := mcproto.ReadString(payload)
	require.NoError(t, err)
	assert.Contains(t, jsonStr, "long handshake asleep")

	frame, err = mcproto.ReadFrame(reader, conn.RemoteAddr())
	require.NoError(t, err, "expected a pong")
	payload = bytes.NewReader(frame.Payload)
	packetID, err = mcproto.ReadVarInt(payload)
	require.NoError(t, err)
	assert.Equal(t, mcproto.PacketIdPingRequest, packetID)
	var pongTimestamp int64
	require.NoError(t, binary.Read(payload, binary.BigEndian, &pongTimestamp))
	assert.Equal(t, pingTimestamp, pongTimestamp)
}
