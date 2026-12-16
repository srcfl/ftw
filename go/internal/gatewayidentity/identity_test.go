package gatewayidentity

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUnboundNovaIdentityReusesCanonicalKey(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "nova.key")
	first, err := LoadOrCreateUnboundNovaIdentity(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	second, err := LoadOrCreateUnboundNovaIdentity(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if first.PublicKeyHex() != second.PublicKeyHex() {
		t.Fatal("public key changed after reload")
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("key mode = %o, want 600", info.Mode().Perm())
	}
	entries, err := os.ReadDir(filepath.Dir(keyPath))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "nova.key" {
		t.Fatalf("identity created unexpected files: %v", entries)
	}
}

func TestNormalizeGatewayID(t *testing.T) {
	got, err := NormalizeGatewayID(" 0123DCA63201F838F7 ")
	if err != nil || got != "0123dca63201f838f7" {
		t.Fatalf("normalized = %q, err=%v", got, err)
	}
	for _, bad := range []string{"", "0123", "0123dca63201f838fg", "01:23:dc:a6:32:01:f8:38:f7"} {
		if _, err := NormalizeGatewayID(bad); err == nil {
			t.Fatalf("accepted gateway id %q", bad)
		}
	}
}
