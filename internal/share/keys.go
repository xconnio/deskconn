package share

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"

	"github.com/xconnio/deskconn/internal/common"
)

const (
	secretSize = 32
	idSize     = 16
)

// Keys are what a public share's link secret gives: the ticket that logs its holder in, the
// hash the share service keeps of it, and the key mixed into the stream key exchange.
type Keys struct {
	Ticket        string
	AuthTokenHash string
	ContentKey    []byte
}

// DeriveKeys derives a public share's Keys from its link secret.
func DeriveKeys(secret []byte) (*Keys, error) {
	auth, err := common.DeriveKeyHKDF(secret, []byte("deskconn-share-auth"))
	if err != nil {
		return nil, err
	}
	contentKey, err := common.DeriveKeyHKDF(secret, []byte("deskconn-share-content"))
	if err != nil {
		return nil, err
	}
	ticket := base64.RawURLEncoding.EncodeToString(auth)
	return &Keys{Ticket: ticket, AuthTokenHash: TicketHash(ticket), ContentKey: contentKey}, nil
}

// TicketHash is the hash the share service keeps of a public share's ticket.
func TicketHash(ticket string) string {
	hash := sha256.Sum256([]byte(ticket))
	return hex.EncodeToString(hash[:])
}

// ID is the share ID the share service knows a share by, from its 16 bytes.
func ID(id []byte) string { return base64.RawURLEncoding.EncodeToString(id) }

// LinkToken is a public link's fragment: the share's ID and its secret, as one string.
func LinkToken(id, secret []byte) string {
	return base64.RawURLEncoding.EncodeToString(append(append([]byte{}, id...), secret...))
}

// ParseLinkToken is LinkToken's inverse.
func ParseLinkToken(token string) (id, secret []byte, err error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) != idSize+secretSize {
		return nil, nil, errors.New("invalid share link")
	}
	return raw[:idSize], raw[idSize:], nil
}

// PublicLink is the link to a public share on the share site at siteURL; NamedLink the
// one to a share for named users.
func PublicLink(siteURL string, id, secret []byte) string {
	return siteURL + "/#" + LinkToken(id, secret)
}
func NamedLink(siteURL, shareID string) string { return siteURL + "/s/" + shareID }

// NewID is random, but never starts with "-" once encoded (a first byte 0xf8-0xfb), so
// `desk share --revoke <id>` can't take it for a flag.
func NewID() ([]byte, error) {
	for {
		id, err := randomBytes(idSize)
		if err != nil || id[0] < 0xf8 || id[0] > 0xfb {
			return id, err
		}
	}
}

// NewSecret is random.
func NewSecret() ([]byte, error) { return randomBytes(secretSize) }

// ClientSigned and ServerSigned are what the two ends of a share to named users sign.
func ClientSigned(shareID string, clientPublic []byte) []byte {
	return concat([]byte("deskconn-share-client"), []byte(shareID), clientPublic)
}

func ServerSigned(shareID string, clientPublic, serverPublic []byte) []byte {
	return concat([]byte("deskconn-share-server"), []byte(shareID), clientPublic, serverPublic)
}

// ServerKeyExchange is common.ServerKeyExchange with contentKey, a public share's, mixed into the
// shared secret: only holders of the link can derive the stream keys.
func ServerKeyExchange(clientPublic, contentKey []byte) (serverPublic, sendKey, receiveKey []byte, err error) {
	serverPublic, serverPrivate, err := common.CreateX25519KeyPair()
	if err != nil {
		return nil, nil, nil, err
	}
	shared, err := common.PerformKeyExchange(serverPrivate, clientPublic)
	if err != nil {
		return nil, nil, nil, err
	}
	sendKey, receiveKey, err = streamKeys(shared, contentKey, "backendToFrontend", "frontendToBackend")
	return serverPublic, sendKey, receiveKey, err
}

// ClientKeyExchange is ServerKeyExchange's downloader side.
func ClientKeyExchange(clientPrivate, serverPublic, contentKey []byte) (sendKey, receiveKey []byte, err error) {
	shared, err := common.PerformKeyExchange(clientPrivate, serverPublic)
	if err != nil {
		return nil, nil, err
	}
	return streamKeys(shared, contentKey, "frontendToBackend", "backendToFrontend")
}

func streamKeys(shared, contentKey []byte, send, receive string) (sendKey, receiveKey []byte, err error) {
	secret := concat(shared, contentKey)
	if sendKey, err = common.DeriveKeyHKDF(secret, []byte(send)); err != nil {
		return nil, nil, err
	}
	receiveKey, err = common.DeriveKeyHKDF(secret, []byte(receive))
	return sendKey, receiveKey, err
}

func concat(parts ...[]byte) []byte {
	var out []byte
	for _, part := range parts {
		out = append(out, part...)
	}
	return out
}

func randomBytes(n int) ([]byte, error) {
	b := make([]byte, n)
	_, err := rand.Read(b)
	return b, err
}
