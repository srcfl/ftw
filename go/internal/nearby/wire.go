// Package nearby lets a phone beside a new box pair with it over Bluetooth,
// so nobody opens the box's page first. Proposed: the protocol, and being
// near a new box as proof of owning it, await review.
//
// A box with no owner advertises a setup service. A phone reads what the box
// says of itself, then writes one ask: a version and a key it made for this
// ask. The box answers with the pairing link its Settings QR shows, sealed
// to that key, and the link then pairs as a scanned one does. Nothing else
// crosses, and a box with an owner is not on the air at all.
//
// The phone's side is NearbyWire in srcfl/ftw-app. Both sides open the same
// vector, made outside either with Python's cryptography (wire_test.go).
package nearby

import (
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"

	"golang.org/x/crypto/chacha20poly1305"
)

// The setup service and its two characteristics, as BlueZ names them.
const (
	// ServiceUUID is advertised only while the box has no owner.
	ServiceUUID = "7b1f0001-6c5e-4f2a-9d3b-f7a2e5c40b17"
	// InfoUUID is read: what the box says of itself, as JSON (Info).
	InfoUUID = "7b1f0002-6c5e-4f2a-9d3b-f7a2e5c40b17"
	// PairUUID takes the ask as a write; the reply comes back as
	// notifications.
	PairUUID = "7b1f0003-6c5e-4f2a-9d3b-f7a2e5c40b17"
)

const (
	// Version is the first byte of an ask and of its answer.
	Version byte = 1
	// refused is the first byte of a no.
	refused  byte = 0
	keyBytes      = 32
	label         = "ftw.nearby.pair.v1"
	// maxReason is how much of a refusal's word the phone reads.
	maxReason = 32
	// MaxName is the longest name the phone accepts.
	MaxName = 32
	// minChunk keeps a chunk longer than the two bytes of length.
	minChunk = 3
)

// The words of a refusal.
const (
	// ReasonOwned: the box has an owner, or its setup time has passed.
	ReasonOwned = "owned"
	// ReasonBusy: another ask is under way.
	ReasonBusy = "busy"
	// ReasonFailed: the box could not make a link, or the ask made no sense.
	ReasonFailed = "failed"
)

// StateNew is Info.State while the box has no owner. Only a new box pairs
// this way.
const StateNew = "new"

// Info is what a box says of itself before anyone pairs. It is read in the
// clear, so it holds nothing a stranger in range may not know.
type Info struct {
	// V is the protocol version the box speaks.
	V int `json:"v"`
	// Name is the box's own name, as the app shows the box once paired.
	Name string `json:"name"`
	// State is StateNew while the box has no owner.
	State string `json:"state"`
}

// ErrMalformed is an ask that is not this protocol's.
var ErrMalformed = errors.New("nearby: not an ask this box understands")

// InfoBytes is Info as the characteristic holds it.
func InfoBytes(name, state string) []byte {
	raw, _ := json.Marshal(Info{V: int(Version), Name: name, State: state})
	return raw
}

// Seal is one answer in the making: the secret with the phone is agreed, and
// the link is not yet sealed. Agreeing first lets the box make a link only
// for an ask that can open it.
type Seal struct {
	aead   cipher.AEAD
	boxKey []byte
	nonce  []byte
}

// NewSeal reads the phone's ask and agrees on the secret. random gives the
// box's key for this one answer and the nonce.
func NewSeal(request []byte, random io.Reader) (*Seal, error) {
	mine, err := ecdh.X25519().GenerateKey(random)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, chacha20poly1305.NonceSize)
	if _, err := io.ReadFull(random, nonce); err != nil {
		return nil, err
	}
	return newSeal(request, mine, nonce)
}

// newSeal is NewSeal with the key and the nonce given, for the vector.
func newSeal(request []byte, mine *ecdh.PrivateKey, nonce []byte) (*Seal, error) {
	if len(request) != 1+keyBytes || request[0] != Version {
		return nil, ErrMalformed
	}
	phoneKey := request[1:]
	phone, err := ecdh.X25519().NewPublicKey(phoneKey)
	if err != nil {
		return nil, ErrMalformed
	}
	// A key of low order gives no secret; ECDH refuses it.
	shared, err := mine.ECDH(phone)
	if err != nil {
		return nil, ErrMalformed
	}
	boxKey := mine.PublicKey().Bytes()
	// Both public keys salt the secret, so an answer to another ask never
	// opens.
	salt := append(append(make([]byte, 0, 2*keyBytes), phoneKey...), boxKey...)
	secret, err := hkdf.Key(sha256.New, shared, salt, label, chacha20poly1305.KeySize)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.New(secret)
	if err != nil {
		return nil, err
	}
	return &Seal{aead: aead, boxKey: boxKey, nonce: nonce}, nil
}

// Answer is the reply that carries link: the version, the box's key for
// this answer, the nonce and the sealed link. A seal answers once.
func (s *Seal) Answer(link string) []byte {
	out := make([]byte, 0, 1+len(s.boxKey)+len(s.nonce)+len(link)+s.aead.Overhead())
	out = append(out, Version)
	out = append(out, s.boxKey...)
	out = append(out, s.nonce...)
	return s.aead.Seal(out, s.nonce, []byte(link), nil)
}

// Refusal is the box's no, with one short word for why.
func Refusal(reason string) []byte {
	if len(reason) > maxReason {
		reason = reason[:maxReason]
	}
	return append([]byte{refused}, reason...)
}

// Chunks cuts a reply to what one notification carries: two bytes of length,
// then the reply, size bytes at a time.
func Chunks(reply []byte, size int) [][]byte {
	if size < minChunk {
		size = minChunk
	}
	framed := make([]byte, 0, 2+len(reply))
	framed = append(framed, byte(len(reply)>>8), byte(len(reply)))
	framed = append(framed, reply...)
	var out [][]byte
	for len(framed) > 0 {
		n := min(size, len(framed))
		out = append(out, framed[:n])
		framed = framed[n:]
	}
	return out
}
