// Package appkit is what an app served next to deskconnd needs, like media-app or
// remotecontrol-app (see the README's "Adding an app"): where deskconnd's local socket is,
// how to register the app's apps and follow whether they're enabled, the end-to-end
// encryption every app's procedures use, and the thumbnails deskconnd makes.
package appkit

import (
	"context"
	"path/filepath"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/deskconn/internal/thumbnail"
	"github.com/xconnio/xconn/bindings/go"
)

// LocalRealm is the local application realm joined by Connect.
const LocalRealm = common.LocalRealm

// ProcedureAppRegister registers the apps a session serves, with a JSON list of
// {"id", "name", "key_exchange", "requires", "default_off"}. They're listed until the
// session leaves.
const ProcedureAppRegister = common.ProcedureAppRegister

// ProcedureCapabilitiesList lists every app, with whether it's enabled. It's end-to-end
// encrypted: call it with EncryptedCall, with keys from a ClientKeyExchange with
// ProcedureKeyExchange, deskconnd's own. TopicCapabilitiesChanged is published with the same
// list, plain, when an app is enabled or disabled.
const (
	ProcedureCapabilitiesList = common.ProcedureCapabilitiesList
	ProcedureKeyExchange      = common.ProcedureKeyExchange
	TopicCapabilitiesChanged  = common.TopicCapabilitiesChanged
)

const (
	ErrInvalidArgument = common.ErrInvalidArgument
	ErrNotAuthorized   = common.ErrNotAuthorized
	ErrOperationFailed = common.ErrOperationFailed
)

// CfgDirectory is deskconnd's config directory, ~/.deskconn, where its socket and
// config.yml are.
func CfgDirectory() (string, error) {
	return common.CfgDirectory()
}

// SocketURI is the Unix socket URI. Use Connect for a Windows-compatible connection.
func SocketURI(cfgDirectory string) string {
	return connectivity.UnixSocketURI(filepath.Join(cfgDirectory, "deskconn.sock"))
}

// Connect joins deskconnd's local application realm on Unix or Windows.
func Connect(ctx context.Context, cfgDirectory string) (*xconn.Session, error) {
	return connectivity.ConnectDaemon(ctx, cfgDirectory)
}

// Handler serves one of an app's procedures: req is the decrypted request, nil when there
// is none, and the result is sent as JSON. Return an *xconn.Error to choose the error URI
// the client gets; any other error is ErrOperationFailed.
type Handler = common.AppHandler

// Encryption serves an app's key exchange and end-to-end encrypts its procedures with each
// caller's keys: Register its key exchange, then wrap each procedure's Handler with
// Encrypted.
type Encryption = common.AppEncryption

func NewEncryption() *Encryption {
	return common.NewAppEncryption()
}

// SessionKeys are the keys a client derives from a key exchange (see ClientKeyExchange).
type SessionKeys = common.SessionKeys

// ClientKeyExchange exchanges keys with an app's keyExchange procedure as a client does,
// e.g. to test the app.
func ClientKeyExchange(session *xconn.Session, keyExchange string) (*SessionKeys, error) {
	return common.ClientKeyExchangeWith(session, keyExchange)
}

// EncryptedCall calls procedure as a client does, with payload encrypted with keys, and
// returns the decrypted result.
func EncryptedCall(session *xconn.Session, procedure string, payload []byte, keys *SessionKeys) ([]byte, error) {
	return common.EncryptedCall(session, procedure, payload, keys)
}

// MaxThumbnailSourceSize is the largest image ImageThumbnail is used for, and
// ThumbnailMaxDim is the longest side of a thumbnail, in pixels.
const (
	MaxThumbnailSourceSize = thumbnail.MaxThumbnailSourceSize
	ThumbnailMaxDim        = thumbnail.ThumbnailMaxDim
)

// ImageThumbnail, VideoThumbnail and PDFThumbnail return a base64 JPEG thumbnail of the
// file at path, like deskconnd's file browser shows, or "" if it can't be made. Videos
// need ffmpeg and PDFs pdftocairo.
func ImageThumbnail(path string) string { return thumbnail.ImageThumbnail(path) }
func VideoThumbnail(path string) string { return thumbnail.VideoThumbnail(path) }
func PDFThumbnail(path string) string   { return thumbnail.PDFThumbnail(path) }
