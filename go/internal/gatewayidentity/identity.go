// Package gatewayidentity defines FTW's one gateway identity contract.
package gatewayidentity

import (
	"crypto/elliptic"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

const (
	GatewayIDBytes   = 9
	PublicKeyBytes   = 64
	SignatureBytes   = 64
	GatewayIDHexSize = GatewayIDBytes * 2
)

// Identity exposes no private key bytes. Sign hashes the message once with
// SHA-256 and returns raw P-256 r||s bytes. Each caller must use a unique,
// versioned purpose tag in the message.
type Identity interface {
	GatewayID() string
	PublicKey() []byte
	Sign(message []byte) ([]byte, error)
}

type Source string

const SourceSoftware Source = "software"

// NormalizeGatewayID accepts one 9-byte hexadecimal gateway ID and returns
// its lower-case wire form.
func NormalizeGatewayID(raw string) (string, error) {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if len(raw) != GatewayIDHexSize {
		return "", fmt.Errorf("gateway id must contain %d hex characters", GatewayIDHexSize)
	}
	decoded, err := hex.DecodeString(raw)
	if err != nil || len(decoded) != GatewayIDBytes {
		return "", fmt.Errorf("gateway id must contain %d hex characters", GatewayIDHexSize)
	}
	return hex.EncodeToString(decoded), nil
}

func Validate(identity Identity) error {
	if identity == nil {
		return errors.New("identity is nil")
	}
	if _, err := NormalizeGatewayID(identity.GatewayID()); err != nil {
		return err
	}
	return ValidatePublicKey(identity.PublicKey())
}

func ValidatePublicKey(raw []byte) error {
	if len(raw) != PublicKeyBytes {
		return fmt.Errorf("public key must contain %d bytes", PublicKeyBytes)
	}
	x := new(big.Int).SetBytes(raw[:32])
	y := new(big.Int).SetBytes(raw[32:])
	if !elliptic.P256().IsOnCurve(x, y) {
		return errors.New("public key is not a P-256 point")
	}
	return nil
}
