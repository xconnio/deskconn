package connectivity

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/url"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/auth"
)

// Standalone URL schemes: yamux://host:port (TCP, without TLS), quic://host:port, or
// https://host:port[/path] for WebTransport.
const (
	SchemeYamux        = "yamux"
	SchemeQUIC         = "quic"
	SchemeWebTransport = "https"
)

// ParseStandaloneURL checks a standalone machine URL (see SchemeQUIC/SchemeWebTransport) and
// returns it, with WebTransport's path defaulting to WebTransportPath.
func ParseStandaloneURL(rawURL string) (*url.URL, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid url %q: %w", rawURL, err)
	}
	switch u.Scheme {
	case SchemeYamux, SchemeQUIC, SchemeWebTransport:
	default:
		return nil, fmt.Errorf("unsupported url scheme %q (use yamux://host:port, quic://host:port, or "+
			"https://host:port for WebTransport)", u.Scheme)
	}
	if u.Host == "" || u.Port() == "" {
		return nil, fmt.Errorf("invalid url %q: missing host:port", rawURL)
	}
	if u.Scheme == SchemeWebTransport && (u.Path == "" || u.Path == "/") {
		u.Path = WebTransportPath
	}
	return u, nil
}

// StandaloneTLSConfig is how the client verifies a standalone machine's certificate: pinned
// to certHash (its SHA-256 fingerprint, which userd prints) when set, e.g. for a
// self-signed certificate, otherwise against the system's trusted CAs.
func StandaloneTLSConfig(certHash string) (*tls.Config, error) {
	if certHash != "" {
		return common.PinnedTLSConfig(certHash)
	}
	return &tls.Config{MinVersion: tls.VersionTLS13}, nil
}

// ConnectStandalone connects to the standalone machine at rawURL (see ParseStandaloneURL)
// over yamux, QUIC or WebTransport, and joins realm.
func ConnectStandalone(ctx context.Context, rawURL, certHash, realm string,
	authenticator auth.ClientAuthenticator) (*MachineConn, error) {
	u, err := ParseStandaloneURL(rawURL)
	if err != nil {
		return nil, err
	}
	if u.Scheme == SchemeYamux {
		// yamux has no TLS, so there's no certificate for certHash to pin: refuse one rather
		// than connect unencrypted to a machine that looks pinned.
		if certHash != "" {
			return nil, fmt.Errorf("cert-hash is for quic:// and https:// URLs: yamux has no TLS " +
				"(remove the cert-hash, or use a quic:// URL)")
		}
		client := &xconn.Client{Authenticator: authenticator}
		sess, err := client.Connect(ctx, u.String(), realm)
		if err != nil {
			return nil, err
		}
		return &MachineConn{Session: sess, closeConn: sess.Close, close: sess.Close}, nil
	}
	tlsConfig, err := StandaloneTLSConfig(certHash)
	if err != nil {
		return nil, err
	}

	if u.Scheme == SchemeQUIC {
		sess, err := xconn.ConnectQUIC(ctx, u.Host, realm,
			&xconn.QUICDialerConfig{Authenticator: authenticator, TLSConfig: tlsConfig})
		if err != nil {
			return nil, err
		}
		conn := NewQUICMachineConn(sess)
		conn.close = closeSessionAndConn(sess.Close, conn.closeConn)
		return conn, nil
	}

	sess, err := xconn.ConnectWebTransport(ctx, u.String(), realm,
		&xconn.WebTransportDialerConfig{Authenticator: authenticator, TLSClientConfig: tlsConfig})
	if err != nil {
		return nil, err
	}
	closeConn := func() error { return sess.Connection().CloseWithError(0, "") }
	return &MachineConn{
		Session:   sess.Session,
		closeConn: closeConn,
		close:     closeSessionAndConn(sess.Close, closeConn),
	}, nil
}

// closeSessionAndConn leaves the session, then closes the connection it was the only user of.
func closeSessionAndConn(closeSession, closeConn func() error) func() error {
	return func() error {
		err := closeSession()
		_ = closeConn()
		return err
	}
}

// MachineConn owns a machine session and its yamux, QUIC or WebTransport connection.
// Feature streams are attached to ordinary RPC arguments and results.
type MachineConn struct {
	*xconn.Session
	closeConn func() error // the whole connection
	close     func() error // this session
}

// NewQUICMachineConn wraps a QUIC session.
func NewQUICMachineConn(s *xconn.QUICSession) *MachineConn {
	return &MachineConn{
		Session:   s.Session,
		closeConn: s.Connection().Close,
		close:     s.Close,
	}
}

// Connection is the underlying connection shared by the session and its streams.
func (c *MachineConn) Connection() io.Closer { return closerFunc(c.closeConn) }

// Close leaves the WAMP session (and, for a standalone machine, closes the connection).
func (c *MachineConn) Close() error { return c.close() }

type closerFunc func() error

func (f closerFunc) Close() error { return f() }
