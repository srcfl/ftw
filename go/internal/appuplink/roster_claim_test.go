package appuplink

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/srcfl/ftw/go/internal/appenroll"
	"github.com/srcfl/ftw/go/protocol"
)

// A box that waits for its owner lists its claim only when it takes the
// tunnel, which is how the claim arrives.
func TestRosterListsTheClaimOnlyWithTheTunnel(t *testing.T) {
	enroll, err := appenroll.LoadOrCreate(filepath.Join(t.TempDir(), "nova.key"))
	if err != nil {
		t.Fatal(err)
	}
	if err := enroll.SetUpClaim(appenroll.ClaimSource{BoxCode: "7K2PQ-9XM4D"}); err != nil {
		t.Fatal(err)
	}
	want, _ := protocol.BoxClaimLookup("7K2PQ-9XM4D")
	s := CloudRoster{Enroll: enroll, Tunnel: true}.Snapshot("abcdefghijklmnopqrstuvwx23")
	if !bytes.Equal(s.Claim, want) || !s.Unclaimed {
		t.Fatalf("with the tunnel: %+v", s)
	}
	s = CloudRoster{Enroll: enroll}.Snapshot("abcdefghijklmnopqrstuvwx23")
	if s.Claim != nil || s.Unclaimed {
		t.Fatalf("without the tunnel: %+v", s)
	}
}
