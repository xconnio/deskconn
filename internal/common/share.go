package common

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"time"
)

// Shares: a file, folder or secret on a machine, downloaded through share.deskconn.com while the
// machine is online. The share service (deskconn-share) keeps who may download what and when;
// the content never leaves the machine except to a downloader. The protocol is deskconn-share's
// SPEC.md.

// On the machine realm.
const (
	// ProcedureShareOpen returns a byte stream: the downloader's ShareOpenMsg, the machine's
	// ShareOpenReply, then everything encrypted: ShareContent, and for files and folders the
	// downloader's FSOpRead requests, answered as file reads are. In a folder, FSOpList with a
	// RelPath lists that one folder, streamed in ShareStreamed batches: entries are named relative
	// to the shared folder's parent. FSOpShareThumbnails streams thumbnails of Paths.
	ProcedureShareOpen = "com.deskconn.share.open"
	// ProcedureShareAdd (an encrypted call, see EncryptedCall) has the machine serve a ShareAdd.
	ProcedureShareAdd = ProcedureAdminPrefix + "share.add"
	// ProcedureShareRemove takes a share ID: the machine stops serving it.
	ProcedureShareRemove = ProcedureAdminPrefix + "share.remove"
)

// On the cloud realm, served by deskconn-share.
const (
	ProcedureShareCreate    = "com.deskconn.share.create"
	ProcedureShareList      = "com.deskconn.share.list"
	ProcedureShareRevoke    = "com.deskconn.share.revoke"
	ProcedureShareAuthorize = "com.deskconn.share.authorize"
	ProcedureShareRelease   = "com.deskconn.share.release"
	ProcedureShareSync      = "com.deskconn.share.sync"
	// TopicShareRevokeFormat takes the machine ID; events carry the revoked share's ID.
	TopicShareRevokeFormat = "com.deskconn.desktop.%s.share.revoke"
)

const (
	ShareContentTypeFile   = "file"
	ShareContentTypeFolder = "folder"
	ShareContentTypeSecret = "secret"

	// RoleShareGuest is the caller role of a share's downloaders on the machine realm.
	RoleShareGuest = "share:guest"
	// ShareURL is share.deskconn.com's address, for when the share service doesn't say its own.
	ShareURL = "https://share.deskconn.com"
	// ShareDownloadLimit bounds one download: one downloader's WAMP session.
	ShareDownloadLimit = 4 * time.Hour
	// ShareMaxSecret bounds a secret share's secret, in bytes.
	ShareMaxSecret = 64 * 1024
)

// ErrShareNotFound is deskconn-share's error for a share that doesn't exist or isn't served here.
const ErrShareNotFound = "io.xconn.error.share_not_found"

// ShareAdd is what the machine keeps to serve a share. AuthTokenHash and ContentKey are set for
// public shares (whose link carries a secret) and empty for shares to named users. A Path with
// no ContentType is shared as a file or a folder, whichever it is.
type ShareAdd struct {
	ID            string `json:"id"`
	ContentType   string `json:"content_type"`
	Path          string `json:"path,omitempty"`
	Secret        string `json:"secret,omitempty"`
	AuthTokenHash string `json:"auth_token_hash,omitempty"`
	ContentKey    []byte `json:"content_key,omitempty"`
}

// ShareAdded is the machine's answer to ShareAdd: what it will serve.
type ShareAdded struct {
	ContentType string `json:"content_type"`
	Name        string `json:"name"`
	Size        int64  `json:"size"`
}

// ShareOpenMsg is a share.open stream's first frame, in plaintext. A downloader of a share to
// named users signs PublicKey with the key it logged in with (ShareClientSigned).
type ShareOpenMsg struct {
	ShareID         string `json:"share_id"`
	PublicKey       []byte `json:"public_key"`
	ClientKey       string `json:"client_key,omitempty"`
	ClientSignature []byte `json:"client_signature,omitempty"`
}

// ShareOpenReply is the machine's answer, in plaintext. For shares to named users the machine
// signs it with its key (ShareServerSigned). Error is a WAMP error URI.
type ShareOpenReply struct {
	PublicKey []byte `json:"public_key,omitempty"`
	Signature []byte `json:"signature,omitempty"`
	Error     string `json:"error,omitempty"`
	Message   string `json:"message,omitempty"`
}

// FSOpShareThumbnails asks a share stream for thumbnails of FSRequest.Paths, at most
// ShareMaxThumbnails of them.
const (
	FSOpShareThumbnails FSOp = "thumbnails"
	ShareMaxThumbnails       = 100
)

// ShareStreamed is one message of a share stream's streamed answer, after its FSResponse{OK}: a
// batch of an FSOpList's entries, or one FSOpShareThumbnails thumbnail (base64 JPEG), until Done.
// Err, with Done, says why it ended early.
type ShareStreamed struct {
	Entries   []TransferManifestEntry `json:"entries,omitempty"`
	RelPath   string                  `json:"rel_path,omitempty"`
	Thumbnail string                  `json:"thumbnail,omitempty"`
	Done      bool                    `json:"done,omitempty"`
	Err       string                  `json:"error,omitempty"`
}

// ShareContent is the first encrypted message: what the share holds. A folder isn't listed here:
// the downloader browses it with FSOpList requests.
type ShareContent struct {
	ContentType string `json:"content_type"`
	Name        string `json:"name"`
	Size        int64  `json:"size"`
	Secret      string `json:"secret,omitempty"`
}

const (
	shareSecretSize = 32
	shareIDSize     = 16
)

// ShareKeys are what a public share's link secret gives: the ticket that logs its holder in, the
// hash the share service keeps of it, and the key mixed into the stream key exchange.
type ShareKeys struct {
	Ticket        string
	AuthTokenHash string
	ContentKey    []byte
}

func DeriveShareKeys(secret []byte) (*ShareKeys, error) {
	auth, err := DeriveKeyHKDF(secret, []byte("deskconn-share-auth"))
	if err != nil {
		return nil, err
	}
	contentKey, err := DeriveKeyHKDF(secret, []byte("deskconn-share-content"))
	if err != nil {
		return nil, err
	}
	ticket := base64.RawURLEncoding.EncodeToString(auth)
	hash := sha256.Sum256([]byte(ticket))
	return &ShareKeys{Ticket: ticket, AuthTokenHash: hex.EncodeToString(hash[:]), ContentKey: contentKey}, nil
}

// ShareID is the share ID the share service knows a share by, from its 16 bytes.
func ShareID(id []byte) string { return base64.RawURLEncoding.EncodeToString(id) }

// ShareLinkToken is a public link's fragment: the share's ID and its secret, as one string.
func ShareLinkToken(id, secret []byte) string {
	return base64.RawURLEncoding.EncodeToString(append(append([]byte{}, id...), secret...))
}

// ParseShareLinkToken is ShareLinkToken's inverse.
func ParseShareLinkToken(token string) (id, secret []byte, err error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) != shareIDSize+shareSecretSize {
		return nil, nil, errors.New("invalid share link")
	}
	return raw[:shareIDSize], raw[shareIDSize:], nil
}

// PublicShareLink is the link to a public share on the share site at siteURL; NamedShareLink the
// one to a share for named users.
func PublicShareLink(siteURL string, id, secret []byte) string {
	return siteURL + "/#" + ShareLinkToken(id, secret)
}
func NamedShareLink(siteURL, shareID string) string { return siteURL + "/s/" + shareID }

// NewShareID is random, but never starts with "-" once encoded (a first byte 0xf8-0xfb), so
// `desk share revoke <id>` can't take it for a flag.
func NewShareID() ([]byte, error) {
	for {
		id, err := randomBytes(shareIDSize)
		if err != nil || id[0] < 0xf8 || id[0] > 0xfb {
			return id, err
		}
	}
}

// NewShareSecret is random.
func NewShareSecret() ([]byte, error) { return randomBytes(shareSecretSize) }

// ShareClientSigned and ShareServerSigned are what the two ends of a share to named users sign.
func ShareClientSigned(shareID string, clientPublic []byte) []byte {
	return concat([]byte("deskconn-share-client"), []byte(shareID), clientPublic)
}

func ShareServerSigned(shareID string, clientPublic, serverPublic []byte) []byte {
	return concat([]byte("deskconn-share-server"), []byte(shareID), clientPublic, serverPublic)
}

// ShareServerKeyExchange is ServerKeyExchange with contentKey, a public share's, mixed into the
// shared secret: only holders of the link can derive the stream keys.
func ShareServerKeyExchange(clientPublic, contentKey []byte) (serverPublic, sendKey, receiveKey []byte, err error) {
	serverPublic, serverPrivate, err := CreateX25519KeyPair()
	if err != nil {
		return nil, nil, nil, err
	}
	shared, err := PerformKeyExchange(serverPrivate, clientPublic)
	if err != nil {
		return nil, nil, nil, err
	}
	sendKey, receiveKey, err = shareStreamKeys(shared, contentKey, "backendToFrontend", "frontendToBackend")
	return serverPublic, sendKey, receiveKey, err
}

// ShareClientKeyExchange is ShareServerKeyExchange's downloader side.
func ShareClientKeyExchange(clientPrivate, serverPublic, contentKey []byte) (sendKey, receiveKey []byte, err error) {
	shared, err := PerformKeyExchange(clientPrivate, serverPublic)
	if err != nil {
		return nil, nil, err
	}
	return shareStreamKeys(shared, contentKey, "frontendToBackend", "backendToFrontend")
}

func shareStreamKeys(shared, contentKey []byte, send, receive string) (sendKey, receiveKey []byte, err error) {
	secret := concat(shared, contentKey)
	if sendKey, err = DeriveKeyHKDF(secret, []byte(send)); err != nil {
		return nil, nil, err
	}
	receiveKey, err = DeriveKeyHKDF(secret, []byte(receive))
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
