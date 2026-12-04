package share

import (
	"crypto/ed25519"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/xconn/bindings/go"
)

// The machine keeps what it serves in sharesFile, so shares outlive a restart; the share service
// says whether a download may start (share.authorize) and which shares still stand (share.sync,
// revoke events).

const (
	sharesFile = "shares.json"
	// syncGrace keeps a share just added out of a sync that may predate its share.create.
	syncGrace = 5 * time.Minute
	// handshakeTimeout bounds a downloader's first message and the share service's answer.
	handshakeTimeout = 15 * time.Second
)

// Record is a share the machine serves, as kept in sharesFile.
type Record struct {
	common.ShareAdd
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	AddedAt time.Time `json:"added_at"`
	// AddedBy is who added it: only they may remove it, or another admin could remove someone
	// else's share and add one with its ID in front of another file.
	AddedBy string `json:"added_by,omitempty"`
}

// Store is the shares a machine serves: kept on disk, and served to downloaders (Serve) while
// the share service allows it (Follow).
type Store struct {
	mu   sync.Mutex
	file string
	byID map[string]*Record
	// streams are each share's open share.open streams, closed when it stops being served.
	streams   map[string]map[net.Conn]struct{}
	downloads map[downloadKey]*activeDownload
	// gone are sessions that left lately, by when.
	gone   map[uint64]time.Time
	cloud  *xconn.Session
	signer ed25519.PrivateKey
	// unreleased are downloads to give back that the share service didn't hear about: given back
	// when the cloud session is next up. ponytail: kept in memory only; lost on a restart.
	unreleased []*activeDownload
	// expiry drops the next share to end, when it ends.
	expiry *time.Timer
}

// NewStore is the machine's shares, kept in cfgDirectory.
func NewStore(cfgDirectory string) *Store {
	s := &Store{
		file:      filepath.Join(cfgDirectory, sharesFile),
		byID:      map[string]*Record{},
		streams:   map[string]map[net.Conn]struct{}{},
		downloads: map[downloadKey]*activeDownload{},
		gone:      map[uint64]time.Time{},
	}
	s.load()
	s.dropExpired(time.Now())
	return s
}

func (s *Store) load() {
	data, err := os.ReadFile(s.file)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Warnf("shares: %v", err)
		}
		return
	}
	var records []*Record
	if err := json.Unmarshal(data, &records); err != nil {
		log.Warnf("shares: %s: %v", s.file, err)
		return
	}
	for _, record := range records {
		s.byID[record.ID] = record
	}
}

// dropExpired forgets the shares that ended by now: even offline, or connected for weeks, a
// secret isn't kept on disk past its share's end. drop has it run again at the next end.
func (s *Store) dropExpired(now time.Time) {
	s.drop(func(r *Record) bool { return r.NotAfter.IsZero() || now.Before(r.NotAfter) })
}

// saveLocked writes the shares, atomically and readable by the user only: they hold secrets.
func (s *Store) saveLocked() error {
	records := make([]*Record, 0, len(s.byID))
	for _, record := range s.byID {
		records = append(records, record)
	}
	data, err := json.Marshal(records)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.file), sharesFile+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.file)
}

// ErrExists is Put's error for a share ID the machine already serves.
var ErrExists = errors.New("a share with this id exists")

// Put serves record, and keeps it on disk.
func (s *Store) Put(record *Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Never replaced: another admin could swap what's behind someone else's share.
	if s.byID[record.ID] != nil {
		return ErrExists
	}
	s.byID[record.ID] = record
	s.scheduleExpiryLocked()
	return s.saveLocked()
}

// track returns the share id, if it's served, and registers stream as one of its open streams
// until untrack: dropping the share closes it, so a revoke stops a download under way.
func (s *Store) track(id string, stream net.Conn) (*Record, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record := s.byID[id]
	if record == nil {
		return nil, func() {}
	}
	if s.streams[id] == nil {
		s.streams[id] = map[net.Conn]struct{}{}
	}
	s.streams[id][stream] = struct{}{}
	return record, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.streams[id], stream)
		if len(s.streams[id]) == 0 {
			delete(s.streams, id)
		}
	}
}

// drop stops serving the shares keep says no to, and closes their open streams.
func (s *Store) drop(keep func(*Record) bool) {
	s.mu.Lock()
	var open []net.Conn
	changed := false
	for id, record := range s.byID {
		if !keep(record) {
			delete(s.byID, id)
			for stream := range s.streams[id] {
				open = append(open, stream)
			}
			changed = true
		}
	}
	if changed {
		if err := s.saveLocked(); err != nil {
			log.Warnf("shares: %v", err)
		}
	}
	s.scheduleExpiryLocked()
	s.mu.Unlock()
	for _, stream := range open {
		_ = stream.Close()
	}
}

func (s *Store) remove(id string) { s.drop(func(r *Record) bool { return r.ID != id }) }

// RemoveAddedBy removes share id if authid added it, or it's gone already.
func (s *Store) RemoveAddedBy(id, authid string) bool {
	s.mu.Lock()
	record := s.byID[id]
	s.mu.Unlock()
	if record != nil && record.AddedBy != authid {
		return false
	}
	s.remove(id)
	return true
}

// TicketValid reports whether ticket is the link's ticket of public share id, served here: its
// holder may connect to this machine directly (WebRTC), to download it.
func (s *Store) TicketValid(id, ticket string) bool {
	s.mu.Lock()
	record := s.byID[id]
	s.mu.Unlock()
	return record != nil && record.AuthTokenHash != "" &&
		subtle.ConstantTimeCompare([]byte(TicketHash(ticket)), []byte(record.AuthTokenHash)) == 1
}

// ServesNamed reports whether a share to named users is served here: they may connect to this
// machine directly (WebRTC), and share.open checks each is a recipient.
func (s *Store) ServesNamed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, record := range s.byID {
		if record.AuthTokenHash == "" {
			return true
		}
	}
	return false
}

// scheduleExpiryLocked has dropExpired run when the next share ends: no timer while none does,
// so a store that's let go leaves nothing running.
func (s *Store) scheduleExpiryLocked() {
	if s.expiry != nil {
		s.expiry.Stop()
		s.expiry = nil
	}
	var next time.Time
	for _, record := range s.byID {
		if !record.NotAfter.IsZero() && (next.IsZero() || record.NotAfter.Before(next)) {
			next = record.NotAfter
		}
	}
	if !next.IsZero() {
		s.expiry = time.AfterFunc(time.Until(next), func() { s.dropExpired(time.Now()) })
	}
}
