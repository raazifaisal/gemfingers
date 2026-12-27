package phone

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
)

// The flags in the data of the authenticator.
const (
	flagTouched  = 0x01 // UP: somebody was there.
	flagVerified = 0x04 // UV: Face ID, Touch ID, or the passcode.
	flagHasKey   = 0x40 // AT: the data holds a new key.
)

// ceremony is what one use of a passkey must be about.
type ceremony struct {
	kind      string // "webauthn.create" or "webauthn.get"
	challenge []byte
	origin    string // With the port: the public page of this Mac has the same name on port 443.
	host      string // The name for which the passkey was made.
	verified  bool   // Ask for the flag UV. Only the test with the official example does not.
}

var errPasskey = errors.New("the passkey does not fit")

// check looks at everything that the browser and the authenticator say about the
// use, but not at the signature.
func (c ceremony) check(clientData, authData []byte) error {
	var client struct {
		Type        string  `json:"type"`
		Challenge   string  `json:"challenge"`
		Origin      string  `json:"origin"`
		CrossOrigin bool    `json:"crossOrigin"` // Older versions of Safari leave it out.
		TopOrigin   *string `json:"topOrigin"`
	}
	if json.Unmarshal(clientData, &client) != nil || client.Type != c.kind || client.Origin != c.origin || client.CrossOrigin || client.TopOrigin != nil {
		return errPasskey
	}
	challenge := base64.RawURLEncoding.EncodeToString(c.challenge)
	if len(c.challenge) == 0 || subtle.ConstantTimeCompare([]byte(client.Challenge), []byte(challenge)) != 1 {
		return errPasskey
	}
	host := sha256.Sum256([]byte(c.host))
	if len(authData) < 37 || [32]byte(authData[:32]) != host {
		return errPasskey
	}
	need := byte(flagTouched)
	if c.verified {
		need |= flagVerified
	}
	if authData[32]&need != need {
		return errPasskey
	}
	return nil
}

// checkUse checks one use of a passkey with its signature.
func (c ceremony) checkUse(key *ecdsa.PublicKey, clientData, authData, signature []byte) error {
	if err := c.check(clientData, authData); err != nil {
		return err
	}
	client := sha256.Sum256(clientData)
	signed := sha256.New()
	signed.Write(authData)
	signed.Write(client[:])
	if key == nil || !ecdsa.VerifyASN1(key, signed.Sum(nil), signature) {
		return errPasskey
	}
	return nil
}

// checkNew checks a passkey that the phone has just made. Nothing signs it: the
// code from the Mac says that the phone is the right one.
func (c ceremony) checkNew(clientData, authData, id, key []byte) error {
	if err := c.check(clientData, authData); err != nil {
		return err
	}
	const at = 37 + 16 // After the hash, the flags, the counter, and the model of the authenticator.
	if authData[32]&flagHasKey == 0 || len(authData) < at+2 {
		return errPasskey
	}
	size := int(binary.BigEndian.Uint16(authData[at:]))
	if size == 0 || size > 1023 || len(authData) < at+2+size || string(authData[at+2:at+2+size]) != string(id) {
		return errPasskey
	}
	_, err := parseKey(key)
	return err
}

// parseKey reads the public key in the form that getPublicKey of the browser
// gives. Only ES256 is asked for, so only a P-256 key is right.
func parseKey(der []byte) (*ecdsa.PublicKey, error) {
	parsed, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, errPasskey
	}
	key, ok := parsed.(*ecdsa.PublicKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errPasskey
	}
	return key, nil
}
