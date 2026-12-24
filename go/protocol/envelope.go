// Package protocol is the wire format between an FTW box and its clients: the
// message names and shapes, the CBOR envelope, the names generated from
// contract/registry.yaml, the history tile geometry and the push catalogue.
//
// It holds shapes and pure functions, and it imports nothing from the box. A
// program that only speaks the protocol, such as FTW Cloud, therefore links no
// control, planner or storage code; CI checks that with go list -deps. What a
// message means to the box — what a hello_ok says, when a command may be
// dispatched — stays in the box's go/internal/appproto. The bytes underneath —
// frame header, bucket padding and the Noise session — belong to package
// appwire, which this package reaches through the narrow FrameCodec interface
// below.
//
// Every age is measured against the box's uptime, never its wall clock. A Pi
// has no RTC and reads 1970 until NTP answers, so a wall-clock age would be
// wrong by decades exactly when a user is looking at it after a power cut.
package protocol

import (
	"fmt"

	"github.com/fxamacker/cbor/v2"
)

// Protocol versions. The client sends a range; the box picks
// min(box max, client max) and degrades rather than refusing.
const (
	// ProtoMin is the oldest version this box will speak at all.
	ProtoMin = 0
	// ProtoMax is the newest.
	ProtoMax = 1
	// ProtoFloor is the frozen subset: fields 1-9 and nothing else. An app
	// too old for full mode still draws the core view here instead of
	// showing a white screen, which is what a hard version wall would give
	// anyone whose service worker pinned an old bundle.
	ProtoFloor = 0
)

// Lanes. Lane 0 is one fixed bucket for the life of a session, because a
// frame size that varies with what happened in the house leaks the
// household's load pattern through otherwise perfect encryption. Its timing
// is not fixed: each reading goes as it lands (docs/protocol-cloud.md,
// "Tunnel"). Anything whose size depends on what the box supports goes on
// lane 1.
const (
	LaneControl uint8 = 0
	LaneBulk    uint8 = 1
)

// FlagTrunc says the delta did not fit its bucket. The rest follows on the
// next tick or as a fresh snapshot on the bulk lane; the bucket never grows.
const FlagTrunc uint8 = 0x02

// Bulk bucket sizes, smallest first.
var BulkBuckets = []int{1024, 4096, 16384}

// Envelope is one message. Deterministic CBOR with text keys.
//
// Unknown keys are ignored on decode and unknown message types are ignored on
// dispatch, in both directions. That is the single rule that lets a newer app
// talk to an older box and the reverse.
type Envelope struct {
	// T is the message type, a stable string.
	T string `cbor:"t"`
	// ID is a request id, u32. Replies echo it. Nil on unsolicited messages.
	ID *uint32 `cbor:"id,omitempty"`
	// B is the body, left encoded so the handler can unmarshal it into the
	// type the message name implies.
	B cbor.RawMessage `cbor:"b,omitempty"`
	// By names the person behind a call from a Sourceful support session:
	// the staff member's id, at most ByMax bytes. FTW Cloud asserts it and
	// the box writes it to its audit log. Absent on every other session.
	By string `cbor:"by,omitempty"`
}

// Frame is one envelope on one lane. Package appwire owns the byte layout, the
// padding and the Noise session; this package only decides what goes in a
// frame and which lane carries it.
type Frame struct {
	Lane  uint8
	Flags uint8
	// Bucket is the padded size the frame must be encoded to.
	Bucket   int
	Envelope Envelope
}

// FrameCodec is the whole of package appwire that this package needs.
// It is declared here rather than imported so the message layer builds,
// tests and reviews on its own.
type FrameCodec interface {
	EncodeFrame(f Frame) ([]byte, error)
	DecodeFrame(b []byte) (Frame, error)
}

// Deterministic encoding, per RFC 8949 core determinism. Both ends agree on
// the bytes so a frame length never depends on which map order a runtime
// happened to choose.
var (
	encMode cbor.EncMode
	decMode cbor.DecMode
)

func init() {
	var err error
	if encMode, err = cbor.CoreDetEncOptions().EncMode(); err != nil {
		panic(err)
	}
	// Duplicate keys are refused; unknown ones are not. A duplicate key is
	// two different claims about the same field and there is no safe way to
	// pick one. An unknown key is just a newer peer.
	opts := cbor.DecOptions{DupMapKey: cbor.DupMapKeyEnforcedAPF}
	if decMode, err = opts.DecMode(); err != nil {
		panic(err)
	}
}

// Marshal encodes a body deterministically.
func Marshal(v any) (cbor.RawMessage, error) {
	b, err := encMode.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("protocol: encode body: %w", err)
	}
	return b, nil
}

// Unmarshal decodes a body. Unknown keys are dropped without complaint.
func Unmarshal(raw cbor.RawMessage, v any) error {
	if len(raw) == 0 {
		return fmt.Errorf("protocol: empty body")
	}
	if err := decMode.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("protocol: decode body: %w", err)
	}
	return nil
}

// EncodeEnvelope renders one envelope to CBOR.
func EncodeEnvelope(e Envelope) ([]byte, error) {
	return encMode.Marshal(e)
}

// DecodeEnvelope parses one envelope, leaving the body encoded.
func DecodeEnvelope(b []byte) (Envelope, error) {
	var e Envelope
	if err := decMode.Unmarshal(b, &e); err != nil {
		return Envelope{}, fmt.Errorf("protocol: decode envelope: %w", err)
	}
	if e.T == "" {
		return Envelope{}, fmt.Errorf("protocol: envelope has no type")
	}
	return e, nil
}

// NewEnvelope builds an outgoing envelope around a body.
func NewEnvelope(t string, id *uint32, body any) (Envelope, error) {
	raw, err := Marshal(body)
	if err != nil {
		return Envelope{}, err
	}
	return Envelope{T: t, ID: id, B: raw}, nil
}

// BulkBucketFor is the smallest bulk bucket a payload fits in, or 0 when it
// fits none. Sizing by the encoded body rather than by a guess keeps a large
// mode catalogue from silently overrunning a bucket.
func BulkBucketFor(payloadBytes int) int {
	// The frame header costs bytes the codec adds; leave room for it rather
	// than have appwire discover the overrun.
	const headerBytes = 6
	for _, b := range BulkBuckets {
		if payloadBytes+headerBytes <= b {
			return b
		}
	}
	return 0
}
