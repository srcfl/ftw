// Package nearby lets a phone beside a new box pair with it over Bluetooth,
// so nobody opens the box's page first. Proposed: the protocol, and being
// near a new box as proof of owning it, await review.
//
// A box advertises a setup service. A phone reads what the box says of
// itself, then writes one ask: a version and a key it made for this ask. A
// box with no owner answers with the pairing link its Settings QR shows,
// sealed to that key, and the link then pairs as a scanned one does. A box
// with an owner refuses.
//
// A new box with no network takes one the same way: the phone pairs with
// the box over Bluetooth (AccessorySetupKit; LE Secure Connections, Just
// Works) and writes a Wi-Fi network on the encrypted link, the network
// iOS's Wi-Fi Infrastructure shares or one typed by hand. Info says whether
// the box is online and how its last join went.
//
// The service is on the air when the box starts and for a minute and a half
// with no phone there (Awake); a phone that is connected keeps it on. After
// that the box is not there to find until it starts again.
//
// An owner's phone can also send the box back to how it came: a factory
// reset. The box gives a number to use once, and the phone answers with a
// proof only a phone paired as an owner can make, from the key it paired
// with and the box's own.
//
// The phone's side is NearbyWire in srcfl/ftw-app. Both sides open the same
// vector, made outside either with Python's cryptography (wire_test.go).
package nearby

import (
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"strings"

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
	// ResetUUID takes an owner's asks for a factory reset the same way.
	ResetUUID = "7b1f0004-6c5e-4f2a-9d3b-f7a2e5c40b17"
	// WifiUUID takes a network for a new box to join, as a write over an
	// encrypted link only. Nothing is read back: Info says how it went.
	WifiUUID = "7b1f0005-6c5e-4f2a-9d3b-f7a2e5c40b17"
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

	// The asks on ResetUUID, after the version: one for a number to use
	// once, one for the reset itself.
	askChallenge byte = 1
	askReset     byte = 2
	// NonceBytes is the length of the number the box gives.
	NonceBytes = 16
	resetLabel = "ftw.nearby.reset.v1"
	tagBytes   = sha256.Size

	// A network on WifiUUID, after the version: flags, the name's length,
	// the name, then the password to the end.
	wifiHidden  byte = 1 << 0 // the network does not say its name
	wifiSAEOnly byte = 1 << 1 // WPA3 only
	wifiFlags        = wifiHidden | wifiSAEOnly
	// MaxSSID is the longest network name Wi-Fi has.
	MaxSSID = 32
	// A WPA passphrase is 8 to 63 printable characters; the key itself is
	// 64 hex digits.
	minPassphrase = 8
	maxPassphrase = 63
	keyHex        = 64
)

// The words of a refusal.
const (
	// ReasonOwned: the box has an owner, or its setup time has passed.
	ReasonOwned = "owned"
	// ReasonBusy: another ask is under way.
	ReasonBusy = "busy"
	// ReasonFailed: the box could not make a link, or the ask made no sense.
	ReasonFailed = "failed"
	// ReasonDenied: the asker did not prove it is an owner's phone.
	ReasonDenied = "denied"
	// ReasonOffline: the box cannot reach FTW Cloud, which a phone pairs
	// through.
	ReasonOffline = "offline"
)

// StateNew is Info.State while the box has no owner. Only a new box pairs
// this way.
const StateNew = "new"

// Info.Wifi: how the last network a phone gave the box went. Empty until a
// phone gives one.
const (
	WifiJoining  = "joining"
	WifiJoined   = "joined"
	WifiPassword = "password" // the network refused the password
	WifiNotFound = "notfound" // no network by that name in range
	WifiAddress  = "address"  // joined, but the network gave no address
	WifiFailed   = "failed"   // anything else, or no way to join here
)

// Info is what a box says of itself before anyone pairs. It is read in the
// clear, so it holds nothing a stranger in range may not know.
type Info struct {
	// V is the protocol version the box speaks.
	V int `json:"v"`
	// Name is the box's own name, as the app shows the box once paired.
	Name string `json:"name"`
	// State is StateNew while the box has no owner.
	State string `json:"state"`
	// Online is true while the box has a way out to the internet, which a
	// phone pairs through.
	Online bool `json:"online"`
	// Wifi is how the last network a phone gave went (WifiJoining...).
	Wifi string `json:"wifi,omitempty"`
}

// ErrMalformed is an ask that is not this protocol's.
var ErrMalformed = errors.New("nearby: not an ask this box understands")

// Bytes is Info as the characteristic holds it.
func (i Info) Bytes() []byte {
	i.V = int(Version)
	raw, _ := json.Marshal(i)
	return raw
}

// Wifi is a network a phone gives the box to join. The password is never
// logged.
type Wifi struct {
	SSID     string
	Password string
	// Hidden: the network does not say its name, so the box asks for it.
	Hidden bool
	// SAEOnly: WPA3 only, no WPA2.
	SAEOnly bool
}

// ParseWifi reads a write on WifiUUID: the version, flags, the name's
// length, the name, and the password (none for an open network).
func ParseWifi(request []byte) (Wifi, error) {
	if len(request) < 4 || request[0] != Version || request[1]&^wifiFlags != 0 {
		return Wifi{}, ErrMalformed
	}
	n := int(request[2])
	if n == 0 || n > MaxSSID || len(request) < 3+n {
		return Wifi{}, ErrMalformed
	}
	w := Wifi{
		SSID:     string(request[3 : 3+n]),
		Password: string(request[3+n:]),
		Hidden:   request[1]&wifiHidden != 0,
		SAEOnly:  request[1]&wifiSAEOnly != 0,
	}
	if !goodPassword(w.Password) {
		return Wifi{}, ErrMalformed
	}
	return w, nil
}

// Bytes is w as the phone writes it.
func (w Wifi) Bytes() []byte {
	var flags byte
	if w.Hidden {
		flags |= wifiHidden
	}
	if w.SAEOnly {
		flags |= wifiSAEOnly
	}
	out := []byte{Version, flags, byte(len(w.SSID))}
	out = append(out, w.SSID...)
	return append(out, w.Password...)
}

// goodPassword is none (an open network), a WPA passphrase, or the 64 hex
// digits of a WPA key.
func goodPassword(p string) bool {
	if p == "" {
		return true
	}
	if len(p) == keyHex {
		for _, c := range []byte(p) {
			if !strings.ContainsRune("0123456789abcdefABCDEF", rune(c)) {
				return false
			}
		}
		return true
	}
	if len(p) < minPassphrase || len(p) > maxPassphrase {
		return false
	}
	for _, c := range []byte(p) {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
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

// Challenge is the box's reply to a phone that asks for a number to use
// once: the version, then the number.
func Challenge(nonce []byte) []byte {
	return append([]byte{Version}, nonce...)
}

// Done is the box's reply to an ask it carried out.
func Done() []byte { return []byte{Version} }

// ResetProof is what an owner's phone sends with a reset: its key, and a
// tag over both keys made with the secret the two keys share and the box's
// number. Only the holder of a paired phone's key, or of the box's, makes
// it, and a number is good once.
type ResetProof struct {
	PhoneKey []byte
	Tag      []byte
}

// ParseControl reads an ask on ResetUUID: a challenge, or a reset with its
// proof.
func ParseControl(request []byte) (challenge bool, proof ResetProof, err error) {
	switch {
	case len(request) == 2 && request[0] == Version && request[1] == askChallenge:
		return true, ResetProof{}, nil
	case len(request) == 2+keyBytes+tagBytes && request[0] == Version && request[1] == askReset:
		return false, ResetProof{PhoneKey: request[2 : 2+keyBytes], Tag: request[2+keyBytes:]}, nil
	}
	return false, ResetProof{}, ErrMalformed
}

// ResetTag is the tag of a reset: HMAC-SHA256 over the phone's key and the
// box's, under a key drawn from the secret the two share (X25519 of one's
// private key and the other's public one), salted with the box's number.
func ResetTag(shared, nonce, phoneKey, boxKey []byte) ([]byte, error) {
	if len(shared) != keyBytes || len(nonce) != NonceBytes || len(phoneKey) != keyBytes || len(boxKey) != keyBytes {
		return nil, ErrMalformed
	}
	key, err := hkdf.Key(sha256.New, shared, nonce, resetLabel, sha256.Size)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(phoneKey)
	mac.Write(boxKey)
	return mac.Sum(nil), nil
}

// CheckResetTag reports whether tag is the reset's tag, in constant time.
func CheckResetTag(shared, nonce, phoneKey, boxKey, tag []byte) bool {
	want, err := ResetTag(shared, nonce, phoneKey, boxKey)
	return err == nil && hmac.Equal(want, tag)
}
