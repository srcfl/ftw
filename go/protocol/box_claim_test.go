package protocol

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"strings"
	"testing"
)

// testdata/box-claim-vectors.json is what FTW Cloud replays: each typed code
// with its ten characters, how the box shows it and its roster lookup, the
// codes the box refuses, one draw from fixed bytes, and one claim payload.
// Regenerate on purpose with:
//
//	go test . -run TestBoxClaimVectors -update-box-claim
var updateBoxClaim = flag.Bool("update-box-claim", false, "rewrite testdata/box-claim-vectors.json")

const boxClaimVectorsPath = "testdata/box-claim-vectors.json"

type boxClaimVectors struct {
	LookupTag string `json:"lookupTag"`
	Codes     []struct {
		Typed  string `json:"typed"`
		Code   string `json:"code"`
		Shown  string `json:"shown"`
		Lookup string `json:"lookup"`
	} `json:"codes"`
	Refused []string `json:"refused"`
	Draw    struct {
		Bytes string `json:"bytes"`
		Code  string `json:"code"`
	} `json:"draw"`
	Claim struct {
		Code     string `json:"code"`
		OfferO   string `json:"offerO"`
		OfferKid string `json:"offerKid"`
		OfferSig string `json:"offerSig"`
		Payload  string `json:"payload"`
	} `json:"claim"`
}

func makeBoxClaimVectors(t *testing.T) boxClaimVectors {
	t.Helper()
	var v boxClaimVectors
	v.LookupTag = BoxClaimLookupTag
	for _, typed := range []string{"7K2PQ-9XM4D", "7k2pq 9xm4d", "0000000000", "ZZZZZ-ZZZZZ", "ilo1o-IL0O1", "  ab cd-ef gh jk "} {
		code, err := NormalizeBoxClaimCode(typed)
		if err != nil {
			t.Fatalf("%q: %v", typed, err)
		}
		lookup, err := BoxClaimLookup(typed)
		if err != nil {
			t.Fatal(err)
		}
		v.Codes = append(v.Codes, struct {
			Typed  string `json:"typed"`
			Code   string `json:"code"`
			Shown  string `json:"shown"`
			Lookup string `json:"lookup"`
		}{typed, code, FormatBoxClaimCode(typed), hex.EncodeToString(lookup)})
	}
	v.Refused = []string{"", "7K2PQ9XM4", "7K2PQ9XM4DD", "7K2PQ9XM4U", "7K2PQ_9XM4D", "7K2PQ9XM4Å", strings.Repeat("-", 33) + "7K2PQ9XM4D"}
	raw := []byte{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd}
	code, err := NewBoxClaimCode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	v.Draw.Bytes, v.Draw.Code = hex.EncodeToString(raw), code
	offer := SignedOffer{O: bytes.Repeat([]byte{0xa1}, 40), Kid: "offer-2026-12", Sig: bytes.Repeat([]byte{0x5e}, 64)}
	payload, err := BoxClaim{Code: "7K2PQ9XM4D", Offer: offer}.Payload()
	if err != nil {
		t.Fatal(err)
	}
	v.Claim.Code, v.Claim.OfferO, v.Claim.OfferKid, v.Claim.OfferSig = "7K2PQ9XM4D", hex.EncodeToString(offer.O), offer.Kid, hex.EncodeToString(offer.Sig)
	v.Claim.Payload = hex.EncodeToString(payload)
	return v
}

func TestBoxClaimVectors(t *testing.T) {
	got := makeBoxClaimVectors(t)
	out, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	out = append(out, '\n')
	if *updateBoxClaim {
		if err := os.WriteFile(boxClaimVectorsPath, out, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stored, err := os.ReadFile(boxClaimVectorsPath)
	if err != nil {
		t.Fatalf("%v (run with -update-box-claim to create it)", err)
	}
	if !bytes.Equal(stored, out) {
		t.Fatalf("%s no longer matches; regenerate with -update-box-claim and pair the change with srcfl/ftw-cloud", boxClaimVectorsPath)
	}

	// The stored file read on its own terms, as FTW Cloud reads it.
	var v boxClaimVectors
	if err := json.Unmarshal(stored, &v); err != nil {
		t.Fatal(err)
	}
	for _, c := range v.Codes {
		norm, err := NormalizeBoxClaimCode(c.Typed)
		if err != nil || norm != c.Code || FormatBoxClaimCode(c.Typed) != c.Shown {
			t.Fatalf("%q: %q %v", c.Typed, norm, err)
		}
		sum := sha256.Sum256([]byte(v.LookupTag + c.Code))
		if hex.EncodeToString(sum[:3]) != c.Lookup {
			t.Fatalf("%q: lookup %x, want %s", c.Typed, sum[:3], c.Lookup)
		}
	}
	for _, bad := range v.Refused {
		if _, err := NormalizeBoxClaimCode(bad); err == nil {
			t.Fatalf("took %q", bad)
		}
		if _, err := BoxClaimLookup(bad); err == nil {
			t.Fatalf("looked up %q", bad)
		}
	}
	payload, _ := hex.DecodeString(v.Claim.Payload)
	if !IsBoxClaimPayload(payload) || IsAgentInvitePayload(payload) {
		t.Fatal("claim payload not told apart from an invitation")
	}
	claim, err := ParseBoxClaim(payload)
	if err != nil || claim.Code != v.Claim.Code || claim.Offer.Kid != v.Claim.OfferKid ||
		hex.EncodeToString(claim.Offer.O) != v.Claim.OfferO || hex.EncodeToString(claim.Offer.Sig) != v.Claim.OfferSig {
		t.Fatalf("payload read back as %+v: %v", claim, err)
	}
}

func TestBoxClaimCodeDraw(t *testing.T) {
	seen := map[string]bool{}
	src := bytes.NewReader(bytes.Repeat([]byte{0xff, 0x00, 0x7f, 0x80, 0x13, 0x37, 0x42}, 64))
	for range 64 {
		code, err := NewBoxClaimCode(src)
		if err != nil {
			t.Fatal(err)
		}
		if norm, err := NormalizeBoxClaimCode(code); err != nil || norm != code {
			t.Fatalf("drew %q, which reads as %q: %v", code, norm, err)
		}
		seen[code] = true
	}
	if _, err := NewBoxClaimCode(bytes.NewReader([]byte{1, 2, 3})); err == nil {
		t.Fatal("drew a code from three bytes")
	}
	// Every 50-bit value has its own code: the top bits of the draw are
	// unused, so codes differ when the low 50 bits differ.
	a, _ := NewBoxClaimCode(bytes.NewReader([]byte{0, 0, 0, 0, 0, 0, 1}))
	b, _ := NewBoxClaimCode(bytes.NewReader([]byte{0, 0, 0, 0, 0, 0, 2}))
	c, _ := NewBoxClaimCode(bytes.NewReader([]byte{0xfc, 0, 0, 0, 0, 0, 1}))
	if a == b || a != c {
		t.Fatalf("draws %q %q %q", a, b, c)
	}
}

func TestBoxClaimPayloadBounds(t *testing.T) {
	offer := SignedOffer{O: []byte{1}, Kid: "k", Sig: []byte{2}}
	if _, err := (BoxClaim{Offer: offer}).Payload(); err == nil {
		t.Fatal("made a claim with no code")
	}
	if _, err := (BoxClaim{Code: strings.Repeat("A", BoxClaimCodeMax+1), Offer: offer}).Payload(); err == nil {
		t.Fatal("made a claim with a long code")
	}
	if _, err := (BoxClaim{Code: "7K2PQ9XM4D", Offer: SignedOffer{O: make([]byte, BoxClaimHandshakeMax)}}).Payload(); err == nil {
		t.Fatal("made a claim past the handshake bound")
	}
	good, err := (BoxClaim{Code: "7K2PQ9XM4D", Offer: offer}).Payload()
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{
		good[:len(good)-1],
		append(bytes.Clone(good), 0),
		append([]byte("ftw.box.claim.v2\x00"), good[len(boxClaimPrefix):]...),
	} {
		if _, err := ParseBoxClaim(bad); err == nil {
			t.Fatalf("read %x", bad)
		}
	}
	// An unknown field is refused, as for every message the box reads strictly.
	extra := append(bytes.Clone(boxClaimPrefix), mustCBOR(t, map[string]any{"code": "7K2PQ9XM4D", "offer": offer, "x": 1})...)
	if _, err := ParseBoxClaim(extra); err == nil {
		t.Fatal("read a claim with an unknown field")
	}
}

func mustCBOR(t *testing.T, v any) []byte {
	t.Helper()
	b, err := encMode.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
