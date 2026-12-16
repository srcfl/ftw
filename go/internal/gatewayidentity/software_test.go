package gatewayidentity

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestBoundSoftwareIdentitySignsWireFormat(t *testing.T) {
	keyBytes := testKeyPEM(t)
	publicKey, privateKey, err := parseSoftwarePrivateKey(keyBytes)
	if err != nil {
		t.Fatal(err)
	}
	identity := &boundSoftwareIdentity{
		gatewayID:  "012300112201334455",
		publicKey:  publicKey,
		privateKey: privateKey,
	}
	message := []byte("ftw-gateway-identity-test/v1\nbound identity")
	signature, err := identity.Sign(message)
	if err != nil {
		t.Fatal(err)
	}
	if !verifyRawSignature(publicKey, message, signature) {
		t.Fatal("bound identity signature did not verify")
	}
	returned := identity.PublicKey()
	returned[0] ^= 1
	if hex.EncodeToString(identity.PublicKey()) == hex.EncodeToString(returned) {
		t.Fatal("public key caller mutated the identity")
	}
}

func TestLoadBoundSoftwareIdentityUsesExactFiles(t *testing.T) {
	if runtime.GOOS != "linux" {
		_, _, err := LoadBoundSoftwareIdentity(filepath.Join(t.TempDir(), "nova.key"))
		if !errors.Is(err, ErrUnsupportedBinding) {
			t.Fatalf("non-Linux error = %v", err)
		}
		return
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(dir, "nova.key")
	keyBytes := testKeyPEM(t)
	if err := os.WriteFile(keyPath, keyBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	publicKey, _, err := parseSoftwarePrivateKey(keyBytes)
	if err != nil {
		t.Fatal(err)
	}
	publicHash := sha256.Sum256(publicKey)
	binding := SoftwareBinding{
		Version:         SoftwareBindingVersion,
		Source:          SourceSoftware,
		InterfaceName:   "enp1s0",
		InterfaceIndex:  7,
		PermanentMAC:    "00:11:22:33:44:55",
		GatewayID:       "012300112201334455",
		PublicKeySHA256: hex.EncodeToString(publicHash[:]),
	}
	sidecar, err := encodeSidecar(binding)
	if err != nil {
		t.Fatal(err)
	}
	sidecarHash := sha256.Sum256(sidecar)
	active := bindingMarker{
		Version: SoftwareBindingVersion, State: "active", Binding: binding,
		SidecarSHA256: hex.EncodeToString(sidecarHash[:]),
	}
	for name, data := range map[string][]byte{
		keyPath + ".home-link.json":  sidecar,
		keyPath + ".home-link.state": mustEncodeMarker(active),
	} {
		if err := os.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	identity, got, err := LoadBoundSoftwareIdentity(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if got != binding || identity.GatewayID() != binding.GatewayID {
		t.Fatalf("loaded identity = %q, binding = %+v", identity.GatewayID(), got)
	}
	if hex.EncodeToString(identity.PublicKey()) != hex.EncodeToString(publicKey) {
		t.Fatal("loaded identity holds a different key")
	}
}

func TestUnboundNovaIdentityIsNotCreatedBesideBindingMetadata(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "nova.key")
	if err := os.WriteFile(
		keyPath+".home-link.state", []byte("binding in progress\n"), 0o600,
	); err != nil {
		t.Fatal(err)
	}
	_, err := LoadOrCreateUnboundNovaIdentity(keyPath)
	if !errors.Is(err, ErrBindingIncomplete) {
		t.Fatalf("create error = %v", err)
	}
	if _, err := os.Lstat(keyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("created a key beside binding metadata: %v", err)
	}
}

// verifyRawSignature checks a raw 64-byte r||s signature over SHA-256(message).
func verifyRawSignature(publicKey, message, signature []byte) bool {
	if ValidatePublicKey(publicKey) != nil || len(signature) != SignatureBytes {
		return false
	}
	public := &ecdsa.PublicKey{
		Curve: elliptic.P256(),
		X:     new(big.Int).SetBytes(publicKey[:32]),
		Y:     new(big.Int).SetBytes(publicKey[32:]),
	}
	digest := sha256.Sum256(message)
	r := new(big.Int).SetBytes(signature[:32])
	s := new(big.Int).SetBytes(signature[32:])
	return ecdsa.Verify(public, digest[:], r, s)
}
