package mcproto

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"strings"
	"testing"
	"unicode"

	"github.com/google/uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadString(t *testing.T) {
	t.Run("Valid UTF-8", func(t *testing.T) {
		var buf bytes.Buffer
		_ = WriteString(&buf, "mc.example.com")
		str, err := ReadString(&buf)
		require.NoError(t, err)
		assert.Equal(t, "mc.example.com", str)
	})

	t.Run("Invalid UTF-8", func(t *testing.T) {
		var buf bytes.Buffer
		invalidBytes := []byte{0x01, 0xd9, 0x20, 0x34, 0xc3, 0x58, 0xdc, 0x0b, 0x85, 0xfe, 0x6b, 0xfd, 0x3b, 0x73, 0x07, 0x11, 0xb4, 0x39, 0x4b, 0x43, 0x2d}
		_ = WriteVarInt(&buf, int32(len(invalidBytes)))
		buf.Write(invalidBytes)

		str, err := ReadString(&buf)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not valid UTF-8")
		assert.Empty(t, str)
	})
}

func TestReadVarInt(t *testing.T) {
	tests := []struct {
		Name     string
		Input    []byte
		Expected int
	}{
		{
			Name:     "Single byte",
			Input:    []byte{0xFA, 0x00},
			Expected: 0x7A,
		},
		{
			Name:     "Two byte",
			Input:    []byte{0x81, 0x04},
			Expected: 0x0201,
		},
		{
			Name:     "Negative one",
			Input:    []byte{0xFF, 0xFF, 0xFF, 0xFF, 0x0F},
			Expected: -1,
		},
		{
			Name:     "Min int32",
			Input:    []byte{0x80, 0x80, 0x80, 0x80, 0x08},
			Expected: math.MinInt32,
		},
		{
			Name:     "Max int32",
			Input:    []byte{0xFF, 0xFF, 0xFF, 0xFF, 0x07},
			Expected: math.MaxInt32,
		},
	}

	for _, tt := range tests {
		t.Run(tt.Name, func(t *testing.T) {
			result, err := ReadVarInt(bytes.NewBuffer(tt.Input))
			require.NoError(t, err)

			assert.Equal(t, tt.Expected, result)
		})
	}
}

func TestReadFrameRejectsNegativeLength(t *testing.T) {
	frame, err := ReadFrame(bytes.NewBuffer([]byte{0xFF, 0xFF, 0xFF, 0xFF, 0x0F}), nil)
	require.Error(t, err)
	assert.Nil(t, frame)
}

// A client that disconnects part-way through a frame must produce an error
// rather than leaving ReadFrame waiting for bytes that will never arrive.
func TestReadFrameTruncatedPayload(t *testing.T) {
	// Frame length 5, but only 2 payload bytes before EOF.
	frame, err := ReadFrame(bytes.NewBuffer([]byte{0x05, 0x00, 0x01}), nil)
	require.Error(t, err)
	assert.Nil(t, frame)
}

func TestReadByteArray(t *testing.T) {
	data, err := ReadByteArray(bytes.NewBufferString("abcd"), 3)
	require.NoError(t, err)
	assert.Equal(t, []byte("abc"), data)

	_, err = ReadByteArray(bytes.NewBufferString("abc"), 4)
	assert.ErrorIs(t, err, io.ErrUnexpectedEOF)

	_, err = ReadByteArray(&bytes.Buffer{}, 4)
	assert.ErrorIs(t, err, io.EOF)
}

func TestDecodeLoginStartHugeKeyLength(t *testing.T) {
	// The length comes from the client, so it must not decide how much memory is allocated
	const keyLength = 64 << 20

	var buf bytes.Buffer
	require.NoError(t, WriteString(&buf, "itzg"))
	buf.WriteByte(1)           // has signature data
	buf.Write(make([]byte, 8)) // expiration time
	require.NoError(t, WriteVarInt(&buf, keyLength))
	buf.WriteString("too short")

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := DecodeLoginStart(ProtocolVersion1_19, buf.Bytes())
	runtime.ReadMemStats(&after)

	assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(keyLength/64))
}

func TestHandshakeThenStatus(t *testing.T) {
	content, err := ReadHexDumpFile("handshake-status.hex")
	require.NoError(t, err)

	reader := bufio.NewReader(bytes.NewReader(content))

	handshakePacket, err := ReadPacket(reader, nil, StateHandshaking)
	require.NoError(t, err)

	handshake, err := DecodeHandshake(handshakePacket.Data)
	require.NoError(t, err)

	assert.Equal(t, "localhost", handshake.ServerAddress)
	assert.Equal(t, uint16(25565), handshake.ServerPort)
	assert.Equal(t, ProtocolVersion1_21_5, handshake.ProtocolVersion)
	assert.Equal(t, StateStatus, handshake.NextState)
}

func TestHandshakeThenLoginStartVersion(t *testing.T) {
	playerUuid := uuid.MustParse("5cddfd26-fc86-4981-b52e-c42bb10bfdef")

	tests := []struct {
		Name                    string
		Filename                string
		ExpectedProtocolVersion ProtocolVersion
		ExpectedPlayerUuid      uuid.UUID
	}{
		{
			Name:                    "1.20.2",
			Filename:                "handshake-login-start-1.21.5.hex",
			ExpectedProtocolVersion: ProtocolVersion1_21_5,
			ExpectedPlayerUuid:      playerUuid,
		},
		// This version only conditionally provides a UUID, and may provide other information
		// as well
		{
			Name:                    "1.19.2-all-info",
			Filename:                "handshake-login-start-1.19.2-all-info.hex",
			ExpectedProtocolVersion: ProtocolVersion1_19_2,
			ExpectedPlayerUuid:      playerUuid,
		},
		{
			Name:                    "1.19.2-min-info",
			Filename:                "handshake-login-start-1.19.2-min-info.hex",
			ExpectedProtocolVersion: ProtocolVersion1_19_2,
			ExpectedPlayerUuid:      uuid.Nil, // No UUID provided in this case
		},
		// This is the last version that does not provide a UUID
		{
			Name:                    "1.18.2",
			Filename:                "handshake-login-start-1.18.2.hex",
			ExpectedProtocolVersion: ProtocolVersion1_18_2,
			ExpectedPlayerUuid:      uuid.Nil, // No UUID provided by this version
		},
	}

	for _, tt := range tests {
		t.Run(tt.Name, func(t *testing.T) {
			content, err := ReadHexDumpFile(tt.Filename)
			require.NoError(t, err)

			reader := bufio.NewReader(bytes.NewReader(content))

			handshakePacket, err := ReadPacket(reader, nil, StateHandshaking)
			require.NoError(t, err)

			handshake, err := DecodeHandshake(handshakePacket.Data)
			require.NoError(t, err)

			assert.Equal(t, "localhost", handshake.ServerAddress)
			assert.Equal(t, uint16(25565), handshake.ServerPort)
			assert.Equal(t, tt.ExpectedProtocolVersion, handshake.ProtocolVersion)
			assert.Equal(t, StateLogin, handshake.NextState)

			loginStartPacket, err := ReadPacket(reader, nil, StateLogin)
			require.NoError(t, err)

			loginStart, err := DecodeLoginStart(handshake.ProtocolVersion, loginStartPacket.Data)
			require.NoError(t, err)

			assert.Equal(t, "itzg", loginStart.Name)
			assert.Equal(t, tt.ExpectedPlayerUuid, loginStart.PlayerUuid)
		})
	}
}

func ReadHexDumpFile(filename string) ([]byte, error) {
	// Read the file content
	content, err := os.ReadFile(filename)
	if err != nil {
		return nil, fmt.Errorf("failed to read file: %w", err)
	}

	// Convert content to string and clean it up
	hexString := string(content)

	// Remove whitespace and newlines
	hexString = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1 // Remove spaces, tabs, newlines
		}
		return r
	}, hexString)

	return hex.DecodeString(hexString)
}

func TestDecodeLoginPluginResponse(t *testing.T) {
	tests := []struct {
		Name       string
		Input      []byte
		MessageID  int32
		Understood bool
		Error      bool
	}{
		{Name: "Not understood", Input: []byte{0x07, 0x00}, MessageID: 7},
		{Name: "Understood with data", Input: []byte{0xAC, 0x02, 0x01, 0xCA, 0xFE}, MessageID: 300, Understood: true},
		{Name: "Missing understood flag", Input: []byte{0x07}, Error: true},
		{Name: "Empty", Input: []byte{}, Error: true},
	}

	for _, tt := range tests {
		t.Run(tt.Name, func(t *testing.T) {
			messageID, understood, err := DecodeLoginPluginResponse(tt.Input)
			if tt.Error {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.MessageID, messageID)
			assert.Equal(t, tt.Understood, understood)
		})
	}

	_, _, err := DecodeLoginPluginResponse("not bytes")
	require.Error(t, err)
}

func TestReadStringRejectsNegativeLength(t *testing.T) {
	var buf bytes.Buffer
	_ = WriteVarInt(&buf, -1)
	buf.WriteString("localhost")

	str, err := ReadString(&buf)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "negative")
	assert.Empty(t, str)
}

func TestReadVarIntRejectsOverlongEncoding(t *testing.T) {
	// A VarInt is at most 5 bytes; a continuation bit on the fifth byte
	// means the encoding is malformed rather than a wider value.
	_, err := ReadVarInt(bytes.NewBuffer([]byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x01}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "too big")
}

// Packet.Length is used to skip the handshake frame in the buffered
// pre-read content, so it must count every byte read from the wire,
// including a multi-byte VarInt frame-length prefix.
func TestReadPacketLengthCountsLengthPrefixBytes(t *testing.T) {
	buildHandshake := func(address string) []byte {
		var payload bytes.Buffer
		_ = WriteVarInt(&payload, PacketIdHandshake)
		_ = WriteVarInt(&payload, int32(ProtocolVersion1_21_5))
		_ = WriteString(&payload, address)
		payload.Write([]byte{0x63, 0xDD}) // port 25565
		_ = WriteVarInt(&payload, int32(StateStatus))

		var framed bytes.Buffer
		_ = WriteVarInt(&framed, int32(payload.Len()))
		framed.Write(payload.Bytes())
		return framed.Bytes()
	}

	t.Run("frame length needs two VarInt bytes", func(t *testing.T) {
		// A long server address pushes the frame length past 127.
		content := buildHandshake(strings.Repeat("a", 150) + ".example.com")
		require.GreaterOrEqual(t, len(content), 128)

		packet, err := ReadPacket(bufio.NewReader(bytes.NewReader(content)), nil, StateHandshaking)
		require.NoError(t, err)
		assert.Equal(t, len(content), packet.Length)
	})

	t.Run("non-canonical length encoding", func(t *testing.T) {
		content := buildHandshake("localhost")
		// Re-encode the frame length using three bytes instead of one.
		payload := content[1:]
		overlong := []byte{byte(len(payload)) | 0x80, 0x80, 0x00}
		content = append(overlong, payload...)

		packet, err := ReadPacket(bufio.NewReader(bytes.NewReader(content)), nil, StateHandshaking)
		require.NoError(t, err)
		assert.Equal(t, len(content), packet.Length)
	})
}
