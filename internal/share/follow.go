package share

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/xconn/bindings/go"
)

// activeDownload is one download: a downloader's session's use of a share, counted once by the
// share service however many streams it opens (a video player seeking opens one each time).
type activeDownload struct {
	shareID       string
	expires       time.Time
	recipientKeys []string
	// number is the one share.authorize gave this download, never given another: share.release
	// names it, so a retried release can't give back two, nor a later download.
	number int
	// limited: the share has a download limit, so no thumbnails (they'd show the files for free).
	limited bool
	served  bool
	// tries counts failed releases: given up after a day of syncs, so one that can never be
	// given back isn't asked about forever.
	tries int
}

type downloadKey struct {
	session uint64
	shareID string
}

// releaseTries is how many times a release is tried: a day of syncs.
const releaseTries = 24 * 6

// SyncInterval is how often a connected machine asks which of its shares still stand.
var SyncInterval = 10 * time.Minute //nolint:gochecknoglobals // tests shorten it

// sync drops the shares the share service no longer stands by (revoked, expired, or never
// created), except those added too recently for it to know of yet.
func (s *Store) sync(ctx context.Context, cloud *xconn.Session) {
	result := cloud.Call(common.ProcedureShareSync).SendContext(ctx)
	if result.Err != nil {
		log.Printf("shares: sync: %v", result.Err)
		return
	}
	var standing []string
	if err := xconn.NewValue(firstArg(result)).Decode(&standing); err != nil {
		log.Warnf("shares: sync: %v", err)
		return
	}
	cutoff := time.Now().Add(-syncGrace)
	s.drop(func(r *Record) bool { return slices.Contains(standing, r.ID) || r.AddedAt.After(cutoff) })
}

func firstArg(result *xconn.Result) any {
	if len(result.Args) == 0 {
		return nil
	}
	return result.Args[0]
}

// machineSigner is the machine's Ed25519 key, from its credentials' hex seed or key.
func machineSigner(privateKey string) (ed25519.PrivateKey, error) {
	raw, err := hex.DecodeString(privateKey)
	if err != nil {
		return nil, err
	}
	switch len(raw) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(raw), nil
	case ed25519.PrivateKeySize:
		return raw, nil
	}
	return nil, fmt.Errorf("invalid key length %d", len(raw))
}

func (s *Store) cloudSession() (*xconn.Session, ed25519.PrivateKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cloud == nil {
		return nil, nil, errors.New("this machine isn't connected to the cloud")
	}
	return s.cloud, s.signer, nil
}

// begin starts or joins key's download. Its first stream asks the share service, which counts it.
// clientKey, for a named share, is the key the downloader signed with: the share service counts
// the download only if it's one of authid's.
func (s *Store) begin(key downloadKey, authid, clientKey string) (*activeDownload, error) {
	s.mu.Lock()
	previous := s.downloads[key]
	if previous != nil && time.Now().Before(previous.expires) {
		s.mu.Unlock()
		return previous, nil
	}
	delete(s.downloads, key)
	unserved := previous != nil && !previous.served // read under the lock: served() sets it
	s.mu.Unlock()
	if unserved {
		s.release(previous) // its 4 hours are up, and a new one is asked for
	}

	cloud, _, err := s.cloudSession()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), handshakeTimeout)
	defer cancel()
	// ponytail: two first streams of one session at once are counted twice; browsers open one first.
	// ponytail: an authorize whose answer is lost was counted, and isn't given back (which count
	// would it name?): a one-time share is used up unseen. A download id the service keeps, per
	// download, would fix it; it needs a table.
	call := cloud.Call(common.ProcedureShareAuthorize).Args(key.shareID, authid)
	if clientKey != "" {
		call = call.Kwarg("client_key", clientKey)
	}
	result := call.SendContext(ctx)
	if result.Err != nil {
		return nil, result.Err
	}
	var authorized struct {
		RecipientKeys []string `json:"recipient_keys"`
		Download      int      `json:"download"`
		Limited       bool     `json:"limited"`
	}
	if err := xconn.NewValue(firstArg(result)).Decode(&authorized); err != nil {
		return nil, err
	}
	download := &activeDownload{
		shareID:       key.shareID,
		expires:       time.Now().Add(downloadLimit),
		recipientKeys: authorized.RecipientKeys,
		number:        authorized.Download,
		limited:       authorized.Limited,
	}
	s.mu.Lock()
	_, left := s.gone[key.session]
	if !left {
		s.downloads[key] = download
	}
	s.mu.Unlock()
	if left {
		// The downloader left while the share service was asked (a tab closed mid-reveal):
		// SessionLeft found nothing to give back then, so it's given back now.
		common.SafeGo(func() { s.release(download) })
		return nil, errors.New("the downloader left")
	}
	return download, nil
}

func (s *Store) served(download *activeDownload) {
	s.mu.Lock()
	download.served = true
	s.mu.Unlock()
}

// release gives back a download the share service counted. Without an answer it's kept and given
// back when the cloud session is next up, or a one-time secret is used up without being sent.
func (s *Store) release(download *activeDownload) {
	cloud, _, err := s.cloudSession()
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), handshakeTimeout)
		err = cloud.Call(common.ProcedureShareRelease).Args(download.shareID).
			Kwargs(map[string]any{"download": download.number}).SendContext(ctx).Err
		cancel()
	}
	if err == nil {
		return
	}
	log.Printf("shares: release %s: %v", download.shareID, err)
	if releaseFinal(err) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	download.tries++
	if download.tries <= releaseTries {
		s.unreleased = append(s.unreleased, download)
	}
}

// releaseFinal reports whether a failed release is the share service's own answer (the share is
// gone, say): anything else, a timeout or the router's no_such_procedure while the service
// redeploys, is tried again.
func releaseFinal(err error) bool {
	var wampErr *xconn.Error
	return errors.As(err, &wampErr) && strings.HasPrefix(wampErr.URI, "io.xconn.error.")
}

// releaseLater gives back the downloads release couldn't.
func (s *Store) releaseLater() {
	s.mu.Lock()
	pending := s.unreleased
	s.unreleased = nil
	s.mu.Unlock()
	for _, download := range pending {
		s.release(download)
	}
}

// SessionLeft ends the downloads of a session that left, giving back those that sent nothing.
func (s *Store) SessionLeft(session uint64) {
	s.mu.Lock()
	// Remembered a while, for a download whose authorize is still under way (see begin).
	now := time.Now()
	for id, at := range s.gone {
		if now.Sub(at) > 2*handshakeTimeout {
			delete(s.gone, id)
		}
	}
	s.gone[session] = now
	var unserved []*activeDownload
	for key, download := range s.downloads {
		if key.session == session {
			delete(s.downloads, key)
			if !download.served {
				unserved = append(unserved, download)
			}
		}
	}
	s.mu.Unlock()
	if len(unserved) > 0 {
		common.SafeGo(func() { // not on the event's goroutine: it asks the share service
			for _, download := range unserved {
				s.release(download)
			}
		})
	}
}

// Follow keeps the machine's shares in step with the share service while cloud is connected:
// revocations as they come, and a sync now and then. It returns when ctx ends.
func (s *Store) Follow(ctx context.Context, cloud *xconn.Session, machineID, privateKey string) {
	signer, err := machineSigner(privateKey)
	if err != nil {
		log.Warnf("shares: machine key: %v", err)
	}
	s.mu.Lock()
	s.cloud, s.signer = cloud, signer
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.cloud == cloud {
			s.cloud = nil
		}
		s.mu.Unlock()
	}()

	topic := fmt.Sprintf(common.TopicShareRevokeFormat, machineID)
	subscription := cloud.Subscribe(topic, func(event *xconn.Event) {
		if id, err := event.ArgString(0); err == nil {
			s.remove(id)
		}
	}).SendContext(ctx)
	if subscription.Err != nil {
		// A Hub that doesn't allow it yet: revoked shares are dropped on the next sync, and the
		// share service refuses their downloads meanwhile.
		log.Printf("shares: follow revocations: %v", subscription.Err)
	} else {
		defer func() { _ = subscription.Unsubscribe() }()
	}

	// Again and again while connected, not only on connecting: a share whose share.create went
	// unanswered, or whose revoke never arrived, would otherwise stay until the machine reconnects.
	interval := SyncInterval // read once: tests set it
	for {
		s.releaseLater() //nolint:contextcheck // a release outlives the session it was for
		s.sync(ctx, cloud)
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}
