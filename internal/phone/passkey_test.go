package phone

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/big"
	"testing"
)

// fakePhone is a phone with passkeys, made in the test. The fields change what
// it says, so that a test can lie in one point.
type fakePhone struct {
	key         *ecdsa.PrivateKey
	id          []byte
	kind        string // Empty: the right one.
	origin      string
	host        string
	flags       byte
	crossOrigin string // More text at the end of the client data.
}

func newFakePhone(t *testing.T, host, origin string) *fakePhone {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 20)
	_, _ = rand.Read(id)
	return &fakePhone{key: key, id: id, host: host, origin: origin, flags: flagTouched | flagVerified, crossOrigin: `,"crossOrigin":false`}
}

func (p *fakePhone) data(kind, challenge string) (clientData, authData []byte) {
	if p.kind != "" {
		kind = p.kind
	}
	clientData = fmt.Appendf(nil, `{"type":%q,"challenge":%q,"origin":%q%s}`, kind, challenge, p.origin, p.crossOrigin)
	host := sha256.Sum256([]byte(p.host))
	authData = append(host[:], p.flags, 0, 0, 0, 0)
	return clientData, authData
}

// use signs a challenge, given as in the client data.
func (p *fakePhone) use(challenge string) (clientData, authData, signature []byte) {
	clientData, authData = p.data("webauthn.get", challenge)
	client := sha256.Sum256(clientData)
	sum := sha256.Sum256(append(append([]byte{}, authData...), client[:]...))
	signature, _ = ecdsa.SignASN1(rand.Reader, p.key, sum[:])
	return clientData, authData, signature
}

// create answers as navigator.credentials.create does.
func (p *fakePhone) create(challenge string) (clientData, authData, spki []byte) {
	clientData, authData = p.data("webauthn.create", challenge)
	authData[32] |= flagHasKey
	authData = append(authData, make([]byte, 16)...)
	authData = binary.BigEndian.AppendUint16(authData, uint16(len(p.id)))
	authData = append(authData, p.id...)
	spki, _ = x509.MarshalPKIXPublicKey(&p.key.PublicKey)
	return clientData, authData, spki
}

func unhex(t *testing.T, text string) []byte {
	t.Helper()
	b, err := hex.DecodeString(text)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The example of the W3C for ES256 (WebAuthn Level 3, 16.2). Its authenticator
// did not verify the user, so it is good only when that is not asked for.
func TestOfficialExample(t *testing.T) {
	key := &ecdsa.PublicKey{
		Curve: elliptic.P256(),
		X:     new(big.Int).SetBytes(unhex(t, "afefa16f97ca9b2d23eb86ccb64098d20db90856062eb249c33a9b672f26df61")),
		Y:     new(big.Int).SetBytes(unhex(t, "930a56b87a2fca66334b03458abf879717c12cc68ed73290af2e2664796b9220")),
	}
	challenge := unhex(t, "39c0e7521417ba54d43e8dc95174f423dee9bf3cd804ff6d65c857c9abf4d408")
	authData := unhex(t, "bfabc37432958b063360d3ad6461c9c4735ae7f8edd46592a5e0f01452b2e4b51900000000")
	clientData := unhex(t, "7b2274797065223a22776562617574686e2e676574222c226368616c6c656e6765223a224f63446e55685158756c5455506f334a5558543049393770767a7a59425039745a63685879617630314167222c226f726967696e223a2268747470733a2f2f6578616d706c652e6f7267222c2263726f73734f726967696e223a66616c73657d")
	signature := unhex(t, "3046022100f50a4e2e4409249c4a853ba361282f09841df4dd4547a13a87780218deffcd380221008480ac0f0b93538174f575bf11a1dd5d78c6e486013f937295ea13653e331e87")
	c := ceremony{kind: "webauthn.get", challenge: challenge, origin: "https://example.org", host: "example.org"}
	if err := c.checkUse(key, clientData, authData, signature); err != nil {
		t.Fatalf("the official example: %v", err)
	}
	c.verified = true
	if c.checkUse(key, clientData, authData, signature) == nil {
		t.Fatal("accepted without a check of the user")
	}
	forged := append([]byte{}, authData...)
	forged[32] |= flagVerified
	if c.checkUse(key, clientData, forged, signature) == nil {
		t.Fatal("the flag is not covered by the signature")
	}
}

func TestPasskeyIsAcceptedOnlyWhenEverythingFits(t *testing.T) {
	const host, origin = "mac.example.ts.net", "https://mac.example.ts.net:8444"
	want := ceremony{kind: "webauthn.get", challenge: []byte("0123456789abcdef0123456789abcdef"), origin: origin, host: host, verified: true}
	said := base64.RawURLEncoding.EncodeToString(want.challenge)
	use := func(change func(p *fakePhone)) error {
		p := newFakePhone(t, host, origin)
		change(p)
		clientData, authData, signature := p.use(said)
		return want.checkUse(&p.key.PublicKey, clientData, authData, signature)
	}
	for name, change := range map[string]func(p *fakePhone){
		"as it should be":                func(p *fakePhone) {},
		"a Safari without crossOrigin":   func(p *fakePhone) { p.crossOrigin = "" },
		"a passkey that is synchronized": func(p *fakePhone) { p.flags |= 0x18 },
	} {
		if err := use(change); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, change := range map[string]func(p *fakePhone){
		"the public page on port 443": func(p *fakePhone) { p.origin = "https://mac.example.ts.net" },
		"another port":                func(p *fakePhone) { p.origin = "https://mac.example.ts.net:8443" },
		"http":                        func(p *fakePhone) { p.origin = "http://mac.example.ts.net:8444" },
		"another host":                func(p *fakePhone) { p.origin = "https://evil.example.ts.net:8444" },
		"a page in a frame":           func(p *fakePhone) { p.crossOrigin = `,"crossOrigin":true` },
		"a page on top":               func(p *fakePhone) { p.crossOrigin = `,"crossOrigin":false,"topOrigin":"https://evil.example"` },
		"the making of a passkey":     func(p *fakePhone) { p.kind = "webauthn.create" },
		"a passkey of another host":   func(p *fakePhone) { p.host = "evil.example.ts.net" },
		"without a check of the user": func(p *fakePhone) { p.flags = flagTouched },
		"without a touch":             func(p *fakePhone) { p.flags = flagVerified },
	} {
		if use(change) == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	p, other := newFakePhone(t, host, origin), newFakePhone(t, host, origin)
	clientData, authData, signature := p.use(said)
	key := &p.key.PublicKey
	if want.checkUse(&other.key.PublicKey, clientData, authData, signature) == nil {
		t.Error("the key of another phone")
	}
	for name, part := range map[string][]byte{"signature": signature, "client data": clientData, "authenticator data": authData} {
		part[len(part)-1] ^= 1
		if want.checkUse(key, clientData, authData, signature) == nil {
			t.Errorf("a changed %s was accepted", name)
		}
		part[len(part)-1] ^= 1
	}
	if err := want.checkUse(key, clientData, authData, signature); err != nil {
		t.Fatalf("the test changed something: %v", err)
	}
	for _, bad := range [][]byte{nil, authData[:36], make([]byte, 37)} {
		if want.checkUse(key, clientData, bad, signature) == nil {
			t.Errorf("%d bytes of authenticator data were accepted", len(bad))
		}
	}
	if want.checkUse(nil, clientData, authData, signature) == nil || want.checkUse(key, nil, authData, signature) == nil {
		t.Error("accepted without a key or without client data")
	}
	want.challenge = []byte("another challenge, also 32 bytes")
	if want.checkUse(key, clientData, authData, signature) == nil {
		t.Error("another challenge")
	}
	want.challenge = nil
	clientData, authData, signature = p.use("")
	if want.checkUse(key, clientData, authData, signature) == nil {
		t.Error("an empty challenge")
	}
}

func TestNewPasskey(t *testing.T) {
	const host, origin = "mac.example.ts.net", "https://mac.example.ts.net:8444"
	want := ceremony{kind: "webauthn.create", challenge: []byte("0123456789abcdef"), origin: origin, host: host, verified: true}
	said := base64.RawURLEncoding.EncodeToString(want.challenge)
	p := newFakePhone(t, host, origin)
	clientData, authData, spki := p.create(said)
	if err := want.checkNew(clientData, authData, p.id, spki); err != nil {
		t.Fatal(err)
	}
	big, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	bigKey, _ := x509.MarshalPKIXPublicKey(&big.PublicKey)
	edwards, _, _ := ed25519.GenerateKey(rand.Reader)
	edKey, _ := x509.MarshalPKIXPublicKey(edwards)
	for name, key := range map[string][]byte{"no key": nil, "P-384": bigKey, "Ed25519": edKey, "rubbish": []byte("x")} {
		if want.checkNew(clientData, authData, p.id, key) == nil {
			t.Errorf("accepted %s", name)
		}
	}
	if want.checkNew(clientData, authData, []byte("other"), spki) == nil {
		t.Error("the ID is not the one in the authenticator data")
	}
	for cut := range len(authData) { // Any shorter data must be refused, not crash.
		if want.checkNew(clientData, authData[:cut], p.id, spki) == nil {
			t.Fatalf("accepted %d of %d bytes", cut, len(authData))
		}
	}
	p.flags = flagTouched
	clientData, authData, spki = p.create(said)
	if want.checkNew(clientData, authData, p.id, spki) == nil {
		t.Error("made without a check of the user")
	}
}
