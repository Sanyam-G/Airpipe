package transfer

import (
	"encoding/binary"
	"encoding/json"
	"errors"
)

type MessageType byte

const (
	MsgTypeMetadata     MessageType = 0x01
	MsgTypeReady        MessageType = 0x02
	MsgTypeComplete     MessageType = 0x03
	MsgTypeError        MessageType = 0x04
	MsgTypeChunk        MessageType = 0x10
	MsgTypeProgress     MessageType = 0x11
	MsgTypeVersion      MessageType = 0x20
	MsgTypeSDPOffer     MessageType = 0x30
	MsgTypeSDPAnswer    MessageType = 0x31
	MsgTypeICECandidate MessageType = 0x32
	MsgTypeP2PReady     MessageType = 0x33
	MsgTypeP2PFail      MessageType = 0x34
	MsgTypePeerJoin     MessageType = 0x35
	MsgTypeSessionEnd   MessageType = 0x36
)

// v3: multi-file batches + SessionEnd. A v2 receiver exits after the first Complete, so mixed versions must fail closed here.
// v4 (AirPipe v5): PBKDF2 passphrase derivation and 32-hex tokens. Older clients land in
// different rooms, so the relay turns them away and the CLI checks /health before starting.
const ProtocolVersion byte = 4

type Metadata struct {
	Filename string `json:"filename"`
	Size     int64  `json:"size"`
	Chunks   int    `json:"chunks"`
}

type Progress struct {
	ChunkIndex  int   `json:"chunk_index"`
	TotalChunks int   `json:"total_chunks"`
	BytesSent   int64 `json:"bytes_sent"`
	TotalBytes  int64 `json:"total_bytes"`
}

type Message struct {
	Type    MessageType
	Payload []byte
}

func EncodeMessage(msg Message) []byte {
	result := make([]byte, 5+len(msg.Payload))
	result[0] = byte(msg.Type)
	binary.BigEndian.PutUint32(result[1:5], uint32(len(msg.Payload)))
	copy(result[5:], msg.Payload)
	return result
}

func DecodeMessage(data []byte) (Message, error) {
	if len(data) < 5 {
		return Message{}, errors.New("message too short")
	}
	msgType := MessageType(data[0])
	payloadLen := binary.BigEndian.Uint32(data[1:5])
	// Compare in 64 bits: 5+payloadLen wraps in uint32 for lengths near 4 GiB.
	if uint64(len(data)) < 5+uint64(payloadLen) {
		return Message{}, errors.New("incomplete message")
	}
	end := 5 + int(payloadLen)
	return Message{
		Type:    msgType,
		Payload: data[5:end],
	}, nil
}

func NewMetadataMessage(filename string, size int64, chunks int) (Message, error) {
	meta := Metadata{Filename: filename, Size: size, Chunks: chunks}
	payload, err := json.Marshal(meta)
	if err != nil {
		return Message{}, err
	}
	return Message{Type: MsgTypeMetadata, Payload: payload}, nil
}

func NewChunkMessage(data []byte) Message {
	return Message{Type: MsgTypeChunk, Payload: data}
}

func NewReadyMessage() Message {
	return Message{Type: MsgTypeReady, Payload: nil}
}

func NewCompleteMessage() Message {
	return Message{Type: MsgTypeComplete, Payload: nil}
}

func NewErrorMessage(errStr string) Message {
	return Message{Type: MsgTypeError, Payload: []byte(errStr)}
}

func NewVersionMessage() Message {
	return Message{Type: MsgTypeVersion, Payload: []byte{ProtocolVersion}}
}

func NewSDPOfferMessage(sdp string) Message {
	return Message{Type: MsgTypeSDPOffer, Payload: []byte(sdp)}
}

func NewSDPAnswerMessage(sdp string) Message {
	return Message{Type: MsgTypeSDPAnswer, Payload: []byte(sdp)}
}

func NewICECandidateMessage(candidate []byte) Message {
	return Message{Type: MsgTypeICECandidate, Payload: candidate}
}

func NewP2PReadyMessage() Message {
	return Message{Type: MsgTypeP2PReady, Payload: nil}
}

func NewP2PFailMessage(reason string) Message {
	return Message{Type: MsgTypeP2PFail, Payload: []byte(reason)}
}

func NewPeerJoinMessage() Message {
	return Message{Type: MsgTypePeerJoin, Payload: nil}
}

func NewSessionEndMessage() Message {
	return Message{Type: MsgTypeSessionEnd, Payload: nil}
}

func ParseMetadata(payload []byte) (Metadata, error) {
	var meta Metadata
	err := json.Unmarshal(payload, &meta)
	return meta, err
}
