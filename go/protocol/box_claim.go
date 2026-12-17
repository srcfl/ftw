package protocol

// The box claim (ADR 0014): how an owner's assistant first reaches a new box
// that has no owner yet, with the code on the box's label or the one
// install.sh printed.
//
// The box lists the first BoxClaimLookupBytes of BoxClaimLookup(code) in its
// signed roster while it waits for its owner, and nothing else about the
// code. The owner types the code at FTW Cloud; FTW Cloud finds the boxes whose
// lookup matches and opens the Noise session it opens for an agent
// invitation. Message 1's payload is BoxClaim.Payload(): the prefix
// "ftw.box.claim.v1\0" and the CBOR map {code, offer}. The box checks the
// code in constant time and counts wrong ones.

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"strings"
)

const (
	// BoxClaimCodeChars is the code's length: ten Crockford base32
	// characters, fifty bits.
	BoxClaimCodeChars = 10
	// BoxClaimLookupBytes is how much of the code's hash the roster carries:
	// 24 of its 50 bits.
	BoxClaimLookupBytes = 3
	// BoxClaimWrongMax wrong codes from one agent key within
	// BoxClaimLockMs lock that key for BoxClaimLockMs, and
	// BoxClaimWrongBoxMax from all keys lock the claim.
	BoxClaimWrongMax          = 5
	BoxClaimWrongBoxMax       = 20
	BoxClaimLockMs      int64 = 60 * 60 * 1000
	// BoxClaimCodeMax is the longest code field the box reads: a typed code
	// with its dash and spaces still in.
	BoxClaimCodeMax = 32
	// BoxClaimHandshakeMax bounds message 1's payload, as for an invitation.
	BoxClaimHandshakeMax = AgentInviteHandshakeMax
)

// boxClaimAlphabet is Crockford base32: no I, L, O or U.
const boxClaimAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// BoxClaimLookupTag starts what the lookup hashes.
const BoxClaimLookupTag = "ftw.box.claim.lookup.v1"

var boxClaimPrefix = []byte("ftw.box.claim.v1\x00")

// ErrBoxClaim is a claim code or claim message the box cannot read.
var ErrBoxClaim = errors.New("protocol: not a box claim")

// NormalizeBoxClaimCode turns a typed code into its ten characters: upper
// case, without spaces or dashes, with I and L read as 1 and O as 0.
func NormalizeBoxClaimCode(typed string) (string, error) {
	if len(typed) > BoxClaimCodeMax {
		return "", ErrBoxClaim
	}
	var b strings.Builder
	for _, r := range typed {
		switch r {
		case ' ', '-', '\t':
			continue
		}
		if r >= 'a' && r <= 'z' {
			r -= 'a' - 'A'
		}
		switch r {
		case 'I', 'L':
			r = '1'
		case 'O':
			r = '0'
		}
		if !strings.ContainsRune(boxClaimAlphabet, r) {
			return "", ErrBoxClaim
		}
		b.WriteRune(r)
	}
	if b.Len() != BoxClaimCodeChars {
		return "", ErrBoxClaim
	}
	return b.String(), nil
}

// FormatBoxClaimCode shows a code as XXXXX-XXXXX. Anything that is not a
// code comes back as it was.
func FormatBoxClaimCode(code string) string {
	norm, err := NormalizeBoxClaimCode(code)
	if err != nil {
		return code
	}
	return norm[:5] + "-" + norm[5:]
}

// NewBoxClaimCode draws a code from r: fifty bits, ten characters.
func NewBoxClaimCode(r io.Reader) (string, error) {
	var raw [7]byte
	if _, err := io.ReadFull(r, raw[:]); err != nil {
		return "", err
	}
	var n uint64
	for _, b := range raw {
		n = n<<8 | uint64(b)
	}
	out := make([]byte, BoxClaimCodeChars)
	for i := range out {
		out[i] = boxClaimAlphabet[n&0x1f]
		n >>= 5
	}
	return string(out), nil
}

// BoxClaimLookup is what the roster carries for code: the first three bytes
// of SHA-256("ftw.box.claim.lookup.v1" ‖ normalised code).
func BoxClaimLookup(code string) ([]byte, error) {
	norm, err := NormalizeBoxClaimCode(code)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(append([]byte(BoxClaimLookupTag), norm...))
	return sum[:BoxClaimLookupBytes], nil
}

// BoxClaim is encrypted inside Noise message 1. Code is the claim code,
// normalised or as typed; Offer binds the sender's own Noise key to what the
// owner chose on FTW Cloud's consent page.
type BoxClaim struct {
	Code  string      `cbor:"code"`
	Offer SignedOffer `cbor:"offer"`
}

// Payload is message 1's payload: the prefix and the claim's CBOR.
func (c BoxClaim) Payload() ([]byte, error) {
	if c.Code == "" || len(c.Code) > BoxClaimCodeMax {
		return nil, ErrBoxClaim
	}
	b, err := encMode.Marshal(c)
	if err != nil || len(b)+len(boxClaimPrefix) > BoxClaimHandshakeMax {
		return nil, ErrBoxClaim
	}
	return append(bytes.Clone(boxClaimPrefix), b...), nil
}

// IsBoxClaimPayload says message 1 carries a claim.
func IsBoxClaimPayload(b []byte) bool { return bytes.HasPrefix(b, boxClaimPrefix) }

// ParseBoxClaim reads message 1's payload. It does not check the code: only
// the box knows it.
func ParseBoxClaim(b []byte) (BoxClaim, error) {
	var c BoxClaim
	if !IsBoxClaimPayload(b) || len(b) > BoxClaimHandshakeMax ||
		strictDec.Unmarshal(b[len(boxClaimPrefix):], &c) != nil || c.Code == "" || len(c.Code) > BoxClaimCodeMax {
		return BoxClaim{}, ErrBoxClaim
	}
	return c, nil
}
