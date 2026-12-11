package nearby

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/chacha20poly1305"
)

// The vector the phone's tests open too (NearbyWireTests in srcfl/ftw-app).
// It was made outside both, with X25519, HKDF-SHA256 and ChaCha20-Poly1305
// from Python's cryptography: phone key 01..20, box key 65..84, nonce c8..d3.
const (
	vectorRequest = "0107a37cbc142093c8b755dc1b10e86cb426374ad16aa853ed0bdfc0b2b86d1c7c"
	vectorReply   = "015714769d116bf76436ae74bc793d2c30ad1903c59ac5273805c7e2698b410c36c8c9cacbcccdcecfd0d1d2d39904803673f39cf481a7cbcc71ecac875006739835368079042a87ff62a6bd3d308165f553475903146a16e055e8f526b75e17a62bd9e6004e"
	vectorLink    = "https://app.ftw.energy/p#v3.nearby-vector"
)

// The reset's vector, made the same way: the phone's static key 01..20, the
// box's 65..84, the box's number a0..af. The app's tests make the same
// request from the same keys.
const (
	vectorResetTag     = "66207b268af94686ce876c621d4bf5af8b983280ff9f552f0854bcef2037309a"
	vectorResetRequest = "010207a37cbc142093c8b755dc1b10e86cb426374ad16aa853ed0bdfc0b2b86d1c7c66207b268af94686ce876c621d4bf5af8b983280ff9f552f0854bcef2037309a"
)

func TestAResetsProofIsTheVectorThePhoneMakes(t *testing.T) {
	phone, box := key(t, run(0x01, 32)), key(t, run(0x65, 32))
	nonce := run(0xa0, NonceBytes)
	phoneKey, boxKey := phone.PublicKey().Bytes(), box.PublicKey().Bytes()
	// Either end reaches the same secret.
	shared, err := box.ECDH(phone.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	if theirs, _ := phone.ECDH(box.PublicKey()); !bytes.Equal(shared, theirs) {
		t.Fatal("the two ends do not share a secret")
	}
	tag, err := ResetTag(shared, nonce, phoneKey, boxKey)
	if err != nil || hex.EncodeToString(tag) != vectorResetTag {
		t.Fatalf("tag %x, %v", tag, err)
	}
	request := unhex(t, vectorResetRequest)
	challenge, proof, err := ParseControl(request)
	if err != nil || challenge || !bytes.Equal(proof.PhoneKey, phoneKey) || !bytes.Equal(proof.Tag, tag) {
		t.Fatalf("parsed %v %x, %v", challenge, proof, err)
	}
	if !CheckResetTag(shared, nonce, proof.PhoneKey, boxKey, proof.Tag) {
		t.Fatal("the vector's proof does not check")
	}
	// Another number, another box or another phone: no proof.
	other := run(0xb0, NonceBytes)
	if CheckResetTag(shared, other, phoneKey, boxKey, tag) || CheckResetTag(shared, nonce, boxKey, phoneKey, tag) ||
		CheckResetTag(run(0x33, 32), nonce, phoneKey, boxKey, tag) {
		t.Fatal("a proof checked that should not")
	}
	if _, err := ResetTag(shared, nonce[:8], phoneKey, boxKey); !errors.Is(err, ErrMalformed) {
		t.Fatalf("a short number: %v", err)
	}
	if challenge, _, err := ParseControl([]byte{Version, askChallenge}); err != nil || !challenge {
		t.Fatalf("a challenge: %v, %v", challenge, err)
	}
	if got := Challenge(nonce); len(got) != 1+NonceBytes || got[0] != Version || !bytes.Equal(got[1:], nonce) {
		t.Fatalf("challenge %x", got)
	}
}

func run(from byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = from + byte(i)
	}
	return out
}

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	raw, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func key(t *testing.T, raw []byte) *ecdh.PrivateKey {
	t.Helper()
	k, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// open is the phone's side: the link in a reply, or the word of a refusal.
func open(phone *ecdh.PrivateKey, reply []byte) (link, refusal string, err error) {
	if len(reply) == 0 {
		return "", "", errors.New("empty reply")
	}
	if reply[0] == refused {
		return "", string(reply[1:]), nil
	}
	if reply[0] != Version || len(reply) <= 1+keyBytes+chacha20poly1305.NonceSize {
		return "", "", errors.New("not a reply")
	}
	boxKey := reply[1 : 1+keyBytes]
	box, err := ecdh.X25519().NewPublicKey(boxKey)
	if err != nil {
		return "", "", err
	}
	shared, err := phone.ECDH(box)
	if err != nil {
		return "", "", err
	}
	salt := append(append([]byte{}, phone.PublicKey().Bytes()...), boxKey...)
	secret, err := hkdf.Key(sha256.New, shared, salt, label, chacha20poly1305.KeySize)
	if err != nil {
		return "", "", err
	}
	aead, err := chacha20poly1305.New(secret)
	if err != nil {
		return "", "", err
	}
	sealed := reply[1+keyBytes:]
	plain, err := aead.Open(nil, sealed[:chacha20poly1305.NonceSize], sealed[chacha20poly1305.NonceSize:], nil)
	return string(plain), "", err
}

// sealed is the box's answer to request, carrying link.
func sealed(t *testing.T, request []byte, link string) []byte {
	t.Helper()
	seal, err := NewSeal(request, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return seal.Answer(link)
}

// assemble is the phone's side of Chunks.
func assemble(t *testing.T, chunks [][]byte) []byte {
	t.Helper()
	var all []byte
	for _, c := range chunks {
		all = append(all, c...)
	}
	if len(all) < 2 {
		t.Fatalf("%d bytes, no length", len(all))
	}
	n := int(all[0])<<8 | int(all[1])
	if len(all) != n+2 {
		t.Fatalf("length says %d, got %d", n, len(all)-2)
	}
	return all[2:]
}

func TestAnswerMakesTheVectorThePhoneOpens(t *testing.T) {
	phone := key(t, run(0x01, 32))
	request := unhex(t, vectorRequest)
	if want := append([]byte{Version}, phone.PublicKey().Bytes()...); !bytes.Equal(request, want) {
		t.Fatalf("the vector's request is not the phone key's ask")
	}
	seal, err := newSeal(request, key(t, run(0x65, 32)), run(0xc8, 12))
	if err != nil {
		t.Fatal(err)
	}
	reply := seal.Answer(vectorLink)
	if got := hex.EncodeToString(reply); got != vectorReply {
		t.Fatalf("reply\n got %s\nwant %s", got, vectorReply)
	}
	link, _, err := open(phone, reply)
	if err != nil || link != vectorLink {
		t.Fatalf("open: %q, %v", link, err)
	}
}

func TestAnAnswerOpensOnlyForItsAsk(t *testing.T) {
	phone, _ := ecdh.X25519().GenerateKey(rand.Reader)
	request := append([]byte{Version}, phone.PublicKey().Bytes()...)
	const link = "https://app.ftw.energy/p#v3.a.b.c.d.e"
	reply := sealed(t, request, link)
	if got, _, err := open(phone, reply); err != nil || got != link {
		t.Fatalf("open: %q, %v", got, err)
	}
	// Two answers to one ask share nothing: a new key and nonce each time.
	again := sealed(t, request, link)
	if bytes.Equal(reply, again) {
		t.Fatal("two answers are the same bytes")
	}
	other, _ := ecdh.X25519().GenerateKey(rand.Reader)
	if _, _, err := open(other, reply); err == nil {
		t.Fatal("another phone opened the answer")
	}
	changed := bytes.Clone(reply)
	changed[len(changed)-1] ^= 1
	if _, _, err := open(phone, changed); err == nil {
		t.Fatal("a changed answer opened")
	}
}

func TestAStrangeAskIsRefused(t *testing.T) {
	phone, _ := ecdh.X25519().GenerateKey(rand.Reader)
	good := append([]byte{Version}, phone.PublicKey().Bytes()...)
	for name, request := range map[string][]byte{
		"empty":           nil,
		"short":           good[:len(good)-1],
		"long":            append(bytes.Clone(good), 0),
		"another version": append([]byte{2}, good[1:]...),
		// The point of order one: every secret made with it is zero.
		"a key with no secret": append([]byte{Version}, make([]byte, keyBytes)...),
	} {
		if _, err := NewSeal(request, rand.Reader); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestARefusalSaysWhyInOneWord(t *testing.T) {
	phone, _ := ecdh.X25519().GenerateKey(rand.Reader)
	_, why, err := open(phone, Refusal(ReasonOwned))
	if err != nil || why != ReasonOwned {
		t.Fatalf("%q, %v", why, err)
	}
	long := Refusal("a reason far longer than the phone will ever read from a box")
	if len(long) != 1+maxReason || long[0] != refused {
		t.Fatalf("%d bytes, first %d", len(long), long[0])
	}
}

func TestAReplyCrossesInPieces(t *testing.T) {
	reply := run(7, 300)
	// 20 bytes is what the oldest Bluetooth link carries at a time.
	for _, size := range []int{20, 182, 509, 4096} {
		chunks := Chunks(reply, size)
		for _, c := range chunks {
			if len(c) == 0 || len(c) > size {
				t.Fatalf("size %d: a chunk of %d", size, len(c))
			}
		}
		if got := assemble(t, chunks); !bytes.Equal(got, reply) {
			t.Fatalf("size %d: the pieces do not make the reply", size)
		}
	}
	// A size too small to carry the length still makes progress.
	if got := assemble(t, Chunks(reply, 0)); !bytes.Equal(got, reply) {
		t.Fatal("size 0: the pieces do not make the reply")
	}
	if got := assemble(t, Chunks(Refusal(ReasonBusy), 20)); !bytes.Equal(got, Refusal(ReasonBusy)) {
		t.Fatal("a refusal does not cross whole")
	}
}

func TestInfoIsWhatThePhoneReads(t *testing.T) {
	raw := Info{Name: "FTW-A1B2C3", State: StateNew}.Bytes()
	if string(raw) != `{"v":1,"name":"FTW-A1B2C3","state":"new","online":false}` {
		t.Fatalf("%s", raw)
	}
	raw = Info{Name: "FTW-A1B2C3", State: StateNew, Online: true, Wifi: WifiJoined}.Bytes()
	if string(raw) != `{"v":1,"name":"FTW-A1B2C3","state":"new","online":true,"wifi":"joined"}` {
		t.Fatalf("%s", raw)
	}
	var info Info
	if err := json.Unmarshal(raw, &info); err != nil || info.V != 1 || info.Name != "FTW-A1B2C3" || info.State != StateNew ||
		!info.Online || info.Wifi != WifiJoined {
		t.Fatalf("%+v, %v", info, err)
	}
	// The phone reads at most 512 bytes and a name of at most 32 characters.
	if len(Info{Name: string(run('A', MaxName)), State: StateNew, Wifi: WifiNotFound}.Bytes()) > 512 {
		t.Fatal("info is longer than the phone reads")
	}
}

// The phone writes a network as these bytes (NearbyWire.wifi in
// srcfl/ftw-app makes the same).
func TestANetworkIsTheBytesThePhoneWrites(t *testing.T) {
	w := Wifi{SSID: "Orion", Password: "correct horse"}
	if got := hex.EncodeToString(w.Bytes()); got != "010005"+"4f72696f6e"+"636f727265637420686f727365" {
		t.Fatalf("%s", got)
	}
	if got := hex.EncodeToString(Wifi{SSID: "Café", Hidden: true, SAEOnly: true}.Bytes()); got != "010305"+"436166c3a9" {
		t.Fatalf("%s", got)
	}
	back, err := ParseWifi(w.Bytes())
	if err != nil || back != w {
		t.Fatalf("%+v, %v", back, err)
	}
}

func TestOnlyANetworkWiFiCouldHaveIsTaken(t *testing.T) {
	key := strings.Repeat("0123456789abcdef", 4)
	for _, w := range []Wifi{
		{SSID: "Open"},
		{SSID: "Home", Password: "12345678"},
		{SSID: "Home", Password: strings.Repeat("x", 63)},
		{SSID: "Home", Password: key},
		{SSID: strings.Repeat("n", MaxSSID), Password: "a password", Hidden: true, SAEOnly: true},
	} {
		if got, err := ParseWifi(w.Bytes()); err != nil || got != w {
			t.Fatalf("%+v: %+v, %v", w, got, err)
		}
	}
	bad := [][]byte{
		nil,
		{Version},
		{2, 0, 4, 'H', 'o', 'm', 'e'},       // another version
		{Version, 4, 4, 'H', 'o', 'm', 'e'}, // a flag nobody knows
		{Version, 0, 0, 'x'},                // no name
		{Version, 0, 33},                    // a name longer than Wi-Fi has
		{Version, 0, 9, 'H', 'o', 'm', 'e'}, // the name runs past the end
		Wifi{SSID: "Home", Password: "1234567"}.Bytes(),               // too short for WPA
		Wifi{SSID: "Home", Password: strings.Repeat("x", 64)}.Bytes(), // 64, not hex
		Wifi{SSID: "Home", Password: strings.Repeat("x", 65)}.Bytes(),
		Wifi{SSID: "Home", Password: "pass\nword"}.Bytes(), // not printable
	}
	for _, b := range bad {
		if _, err := ParseWifi(b); !errors.Is(err, ErrMalformed) {
			t.Fatalf("%x: %v", b, err)
		}
	}
}
