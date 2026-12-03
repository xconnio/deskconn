package userd

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/connectivity"
	"github.com/xconnio/xconn/bindings/go"
)

// Shares, the machine side (see common/share.go and deskconn-share's SPEC.md). The machine keeps
// what it serves in sharesFile, so shares outlive a restart; the share service says whether a
// download may start (share.authorize) and which shares still stand (share.sync, revoke events).

const (
	sharesFile = "shares.json"
	// shareSyncGrace keeps a share just added out of a sync that may predate its share.create.
	shareSyncGrace = 5 * time.Minute
	// shareHandshakeTimeout bounds a downloader's first message and the share service's answer.
	shareHandshakeTimeout = 15 * time.Second
)

var shareIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`)

// sharePathsDenied are never shared, wherever a share root is: they hold the machine's and the
// user's keys. Relative to the home directory.
var sharePathsDenied = []string{".deskconn", ".ssh", ".gnupg"} //nolint:gochecknoglobals // fixed

type shareRecord struct {
	common.ShareAdd
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	AddedAt time.Time `json:"added_at"`
}

// shareDownload is one download: a downloader's session's use of a share, counted once by the
// share service however many streams it opens (a video player seeking opens one each time).
type shareDownload struct {
	expires       time.Time
	recipientKeys []string
	active        int
	served        bool
	released      bool
}

type shareDownloadKey struct {
	session uint64
	shareID string
}

type shares struct {
	mu   sync.Mutex
	file string
	byID map[string]*shareRecord
	// streams are each share's open share.open streams, closed when it stops being served.
	streams   map[string]map[net.Conn]struct{}
	downloads map[shareDownloadKey]*shareDownload
	cloud     *xconn.Session
	signer    ed25519.PrivateKey
}

func newShares(cfgDirectory string) *shares {
	s := &shares{
		file:      filepath.Join(cfgDirectory, sharesFile),
		byID:      map[string]*shareRecord{},
		streams:   map[string]map[net.Conn]struct{}{},
		downloads: map[shareDownloadKey]*shareDownload{},
	}
	data, err := os.ReadFile(s.file)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Warnf("shares: %v", err)
		}
		return s
	}
	var records []*shareRecord
	if err := json.Unmarshal(data, &records); err != nil {
		log.Warnf("shares: %s: %v", s.file, err)
		return s
	}
	for _, record := range records {
		s.byID[record.ID] = record
	}
	return s
}

// saveLocked writes the shares, atomically and readable by the user only: they hold secrets.
func (s *shares) saveLocked() error {
	records := make([]*shareRecord, 0, len(s.byID))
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

func (s *shares) put(record *shareRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byID[record.ID] = record
	return s.saveLocked()
}

// track returns the share id, if it's served, and registers stream as one of its open streams
// until untrack: dropping the share closes it, so a revoke stops a download under way.
func (s *shares) track(id string, stream net.Conn) (*shareRecord, func()) {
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
func (s *shares) drop(keep func(*shareRecord) bool) {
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
	s.mu.Unlock()
	for _, stream := range open {
		_ = stream.Close()
	}
}

func (s *shares) remove(id string) { s.drop(func(r *shareRecord) bool { return r.ID != id }) }

// OnCloudSession follows the share service on the cloud realm's session while it lasts (see
// connectivity.CloudConfig.OnCloudSession).
func (d *Deskconn) OnCloudSession(ctx context.Context, cloud *xconn.Session, machineID string,
	credentials *connectivity.Credentials) {
	s := d.shares
	signer, err := machineSigner(credentials.PrivateKey)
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

	result := cloud.Call(common.ProcedureShareSync).SendContext(ctx)
	if result.Err != nil {
		log.Printf("shares: sync: %v", result.Err)
	} else {
		var standing []string
		if err := xconn.NewValue(firstArg(result)).Decode(&standing); err != nil {
			log.Warnf("shares: sync: %v", err)
		} else {
			cutoff := time.Now().Add(-shareSyncGrace)
			s.drop(func(r *shareRecord) bool { return slices.Contains(standing, r.ID) || r.AddedAt.After(cutoff) })
		}
	}
	<-ctx.Done()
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

func (s *shares) cloudSession() (*xconn.Session, ed25519.PrivateKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cloud == nil {
		return nil, nil, errors.New("this machine isn't connected to the cloud")
	}
	return s.cloud, s.signer, nil
}

// handleShareAdd serves a share, for the machine's owners and admins. Encrypted: a public
// share's content key and a secret share's secret never reach the router.
func (d *Deskconn) handleShareAdd(_ context.Context, inv *xconn.Invocation) *xconn.Result {
	if !isManager(inv) {
		return xconn.NewResultError(common.ErrNotAuthorized, "only the machine's owners and admins may share it")
	}
	enc, errResult := d.callerKeys(inv)
	if errResult != nil {
		return errResult
	}
	var add common.ShareAdd
	if errResult := decryptArgs(enc, inv, &add); errResult != nil {
		return errResult
	}
	record, err := newShareRecord(add)
	if err != nil {
		return xconn.NewResultError(common.ErrInvalidArgument, err.Error())
	}
	if add.ContentType != common.ShareContentTypeSecret {
		if err := d.capabilities.check(filesAppID); err != nil {
			return xconn.NewResultError(common.ErrNotAuthorized, withoutPath(err).Error())
		}
	}
	if err := d.shares.put(record); err != nil {
		return xconn.NewResultError(common.ErrOperationFailed, err.Error())
	}
	return encryptResult(enc, common.ShareAdded{ContentType: record.ContentType, Name: record.Name, Size: record.Size})
}

func (d *Deskconn) handleShareRemove(_ context.Context, inv *xconn.Invocation) *xconn.Result {
	if !isManager(inv) {
		return xconn.NewResultError(common.ErrNotAuthorized, "only the machine's owners and admins may share it")
	}
	id, err := inv.ArgString(0)
	if err != nil {
		return xconn.NewResultError(common.ErrInvalidArgument, err.Error())
	}
	d.shares.remove(id)
	return xconn.NewResult()
}

func newShareRecord(add common.ShareAdd) (*shareRecord, error) {
	if !shareIDPattern.MatchString(add.ID) {
		return nil, errors.New("invalid share id")
	}
	public := add.AuthTokenHash != "" || len(add.ContentKey) > 0
	if public && (len(add.AuthTokenHash) != 64 || len(add.ContentKey) != 32) {
		return nil, errors.New("a public share needs auth_token_hash and a 32-byte content_key")
	}
	record := &shareRecord{ShareAdd: add, AddedAt: time.Now()}
	switch add.ContentType {
	case common.ShareContentTypeSecret:
		if add.Secret == "" || len(add.Secret) > common.ShareMaxSecret || add.Path != "" {
			return nil, fmt.Errorf("a secret share needs a secret of at most %d bytes, and no path", common.ShareMaxSecret)
		}
		record.Name, record.Size = "secret", int64(len(add.Secret))
		return record, nil
	case common.ShareContentTypeFile, common.ShareContentTypeFolder, "":
		if add.Secret != "" {
			return nil, errors.New("only secret shares have a secret")
		}
	default:
		return nil, fmt.Errorf("invalid content type %q", add.ContentType)
	}

	path, err := resolvePath(add.Path)
	if err != nil {
		return nil, err
	}
	if path, err = shareablePath(path); err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, withoutPath(err)
	}
	if record.ContentType == "" {
		record.ContentType = common.ShareContentTypeFile
		if info.IsDir() {
			record.ContentType = common.ShareContentTypeFolder
		}
	}
	switch {
	case record.ContentType == common.ShareContentTypeFile && !info.Mode().IsRegular():
		return nil, errors.New("not a file")
	case record.ContentType == common.ShareContentTypeFolder && !info.IsDir():
		return nil, errors.New("not a folder")
	}
	record.Path, record.Name, record.Size = path, filepath.Base(path), info.Size()
	if record.ContentType == common.ShareContentTypeFolder {
		if record.Size, err = shareFolderSize(path); err != nil {
			return nil, withoutPath(err)
		}
	}
	return record, nil
}

// shareablePath resolves path's symlinks, and refuses it unless it's inside the home
// directory and outside sharePathsDenied.
func shareablePath(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", withoutPath(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if home, err = filepath.EvalSymlinks(home); err != nil {
		return "", err
	}
	if !within(home, resolved) {
		return "", errors.New("only files in the home directory can be shared")
	}
	for _, denied := range sharePathsDenied {
		if within(filepath.Join(home, denied), resolved) {
			return "", fmt.Errorf("~/%s can't be shared", denied)
		}
	}
	return resolved, nil
}

// within reports whether path is root or inside it. Both are clean and absolute.
func within(root, path string) bool {
	return path == root || strings.HasPrefix(path, root+string(filepath.Separator))
}

// shareEntry is a shared folder's entry at path as a downloader sees it, relative to the folder's
// parent (base) as file transfers name them. ok is false for what isn't served: symlinks, special
// files and what can't be shared.
func shareEntry(base, path string, entry fs.DirEntry) (common.TransferManifestEntry, bool, error) {
	if entry.Type()&fs.ModeSymlink != 0 || (entry.Type()&fs.ModeType != 0 && !entry.IsDir()) {
		return common.TransferManifestEntry{}, false, nil
	}
	if _, err := shareablePath(path); err != nil {
		return common.TransferManifestEntry{}, false, nil
	}
	info, err := entry.Info()
	if err != nil {
		return common.TransferManifestEntry{}, false, err
	}
	rel, _ := filepath.Rel(base, path)
	return common.TransferManifestEntry{
		RelPath: filepath.ToSlash(rel),
		Size:    info.Size(),
		Mode:    uint32(info.Mode().Perm()), //nolint:gosec
		IsDir:   entry.IsDir(),
	}, true, nil
}

// shareFolderSize is the size of the files a shared folder serves.
func shareFolderSize(root string) (int64, error) {
	var size int64
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		served, ok, err := shareEntry(root, path, entry)
		switch {
		case err != nil:
			return err
		case !ok && entry.IsDir():
			return filepath.SkipDir
		case !served.IsDir:
			size += served.Size
		}
		return nil
	})
	return size, err
}

// shareFile is the file a read of record's relPath may open: the shared file itself, or a
// file in the shared folder reached without symlinks, still where it may be shared from.
func shareFile(record *shareRecord, relPath string) (string, error) {
	if resolved, err := shareablePath(record.Path); err != nil || resolved != record.Path {
		return "", errors.New("the shared path has moved")
	}
	if record.ContentType == common.ShareContentTypeFile {
		return record.Path, nil
	}
	path := filepath.Join(filepath.Dir(record.Path), filepath.FromSlash(relPath))
	if !within(record.Path, path) {
		return "", errors.New("not in the shared folder")
	}
	resolved, err := shareablePath(path)
	if err != nil {
		return "", err
	}
	if resolved != path {
		return "", errors.New("not in the shared folder")
	}
	return path, nil
}

// handleShareOpen starts one share.open stream (see common.ProcedureShareOpen).
func (d *Deskconn) handleShareOpen(ctx context.Context, inv *xconn.Invocation) *xconn.Result {
	endpoint, worker := net.Pipe()
	tracked, ok := d.streamConns.add(worker)
	if !ok {
		_ = endpoint.Close()
		_ = worker.Close()
		return xconn.NewResultError(common.ErrOperationFailed, "service stopping")
	}
	stop := context.AfterFunc(ctx, func() { _ = tracked.Close() })
	session, authid := inv.Caller(), inv.CallerAuthID()
	go func() { //nolint:contextcheck // The stream owns this worker after the RPC reply.
		defer stop()
		defer tracked.Close()
		d.serveShareOpen(tracked, session, authid)
	}()
	return xconn.NewResult(nil, xconn.DuplexStream(endpoint))
}

func (d *Deskconn) serveShareOpen(stream net.Conn, session uint64, authid string) {
	s := d.shares
	_ = stream.SetDeadline(time.Now().Add(shareHandshakeTimeout))
	var open common.ShareOpenMsg
	if err := common.ReadMsg(stream, &open); err != nil {
		return
	}
	refuse := func(uri, message string) {
		_ = common.WriteMsg(stream, common.ShareOpenReply{Error: uri, Message: message})
	}
	record, untrack := s.track(open.ShareID, stream)
	defer untrack()
	if record == nil {
		refuse(common.ErrShareNotFound, "share not found")
		return
	}
	if len(open.PublicKey) != 32 {
		refuse(common.ErrInvalidArgument, "invalid public key")
		return
	}
	// A folder is browsed with list requests, not sent as a whole.
	content := common.ShareContent{
		ContentType: record.ContentType, Name: record.Name, Size: record.Size, Secret: record.Secret,
	}
	if record.ContentType != common.ShareContentTypeSecret {
		if err := d.capabilities.check(filesAppID); err != nil {
			refuse(common.ErrNotAuthorized, withoutPath(err).Error())
			return
		}
		// Checked before the download is counted: a share whose path moved can't be served.
		if _, err := shareFile(record, filepath.Base(record.Path)); err != nil {
			refuse(common.ErrOperationFailed, err.Error())
			return
		}
	}

	key := shareDownloadKey{session: session, shareID: record.ID}
	download, err := s.begin(key, authid)
	if err != nil {
		var wampErr *xconn.Error
		if errors.As(err, &wampErr) {
			refuse(wampErr.URI, err.Error())
		} else {
			refuse(common.ErrOperationFailed, err.Error())
		}
		return
	}
	defer s.end(key, download)

	named := record.AuthTokenHash == ""
	if named && !signedByRecipient(open, download.recipientKeys) {
		refuse(common.ErrNotAuthorized, "the key exchange isn't signed by a key of a recipient")
		return
	}
	serverPublic, sendKey, receiveKey, err := common.ShareServerKeyExchange(open.PublicKey, record.ContentKey)
	if err != nil {
		refuse(common.ErrOperationFailed, err.Error())
		return
	}
	reply := common.ShareOpenReply{PublicKey: serverPublic}
	if named {
		_, signer, err := s.cloudSession()
		if err != nil || signer == nil {
			refuse(common.ErrOperationFailed, "the machine can't sign the key exchange")
			return
		}
		reply.Signature = ed25519.Sign(signer, common.ShareServerSigned(record.ID, open.PublicKey, serverPublic))
	}
	if err := common.WriteMsg(stream, reply); err != nil {
		return
	}

	if record.ContentType == common.ShareContentTypeSecret {
		if common.WriteEncryptedMsg(stream, content, sendKey) == nil {
			s.served(download)
		}
		_, _ = io.Copy(io.Discard, stream) // until the downloader closes: the reply must arrive
		return
	}
	if err := common.WriteEncryptedMsg(stream, content, sendKey); err != nil {
		return
	}

	for {
		deadline := time.Now().Add(common.FileStreamSessionIdleTimeout)
		if download.expires.Before(deadline) {
			deadline = download.expires
		}
		_ = stream.SetDeadline(deadline)
		var req common.FSRequest
		if err := common.ReadEncryptedMsg(stream, &req, receiveKey); err != nil {
			return
		}
		_ = stream.SetDeadline(download.expires)
		switch req.Op {
		case common.FSOpList:
			// Browsing doesn't use the download up: only a file's bytes, or thumbnails, do.
			if serveShareList(stream, record, req, sendKey) != nil {
				return
			}
		case common.FSOpShareThumbnails:
			served, err := d.serveShareThumbnails(stream, record, req, sendKey)
			if served {
				s.served(download)
			}
			if err != nil {
				return
			}
		case common.FSOpRead:
			served, err := serveShareRead(stream, record, req, sendKey)
			if served {
				s.served(download)
			}
			if err != nil {
				return
			}
		default:
			_ = common.WriteEncryptedMsg(stream, common.FSResponse{Err: "only lists, thumbnails and reads"}, sendKey)
			return
		}
	}
}

// shareListBatch is how many directory entries are read, and sent, at a time.
const shareListBatch = 256

// serveShareList answers one list request: the entries of one folder in the shared folder, named
// as reads name them, streamed as the directory is read, so a folder of any size is listed without
// holding it whole. Like serveShareRead, it returns an error only when the stream should end.
func serveShareList(stream net.Conn, record *shareRecord, req common.FSRequest, sendKey []byte) error {
	send := func(v any) error { return common.WriteEncryptedMsg(stream, v, sendKey) }
	if record.ContentType != common.ShareContentTypeFolder {
		return send(common.FSResponse{Err: "not a folder"})
	}
	path, err := shareFile(record, req.RelPath)
	if err != nil {
		return send(common.FSResponse{Err: err.Error()})
	}
	dir, err := os.Open(path) //nolint:gosec // checked by shareFile
	if err != nil {
		return send(common.FSResponse{Err: withoutPath(err).Error()})
	}
	defer dir.Close()
	if info, err := dir.Stat(); err != nil || !info.IsDir() {
		return send(common.FSResponse{Err: "not a folder"})
	}
	if err := send(common.FSResponse{OK: true}); err != nil {
		return err
	}

	base := filepath.Dir(record.Path)
	for {
		dirEntries, err := dir.ReadDir(shareListBatch)
		entries := make([]common.TransferManifestEntry, 0, len(dirEntries))
		for _, entry := range dirEntries {
			// An entry that went away meanwhile is left out.
			if served, ok, err := shareEntry(base, filepath.Join(path, entry.Name()), entry); ok && err == nil {
				entries = append(entries, served)
			}
		}
		if len(entries) > 0 {
			if err := send(common.ShareStreamed{Entries: entries}); err != nil {
				return err
			}
		}
		switch {
		case errors.Is(err, io.EOF):
			return send(common.ShareStreamed{Done: true})
		case err != nil:
			return send(common.ShareStreamed{Done: true, Err: withoutPath(err).Error()})
		}
	}
}

// serveShareThumbnails answers one thumbnails request: a thumbnail of each image, video and PDF of
// req.Paths, sent as each is ready (made once, kept in the cache the Files app uses). Reports
// whether any was sent: a thumbnail shows the file, so it uses the download as a read does.
func (d *Deskconn) serveShareThumbnails(stream net.Conn, record *shareRecord, req common.FSRequest,
	sendKey []byte) (bool, error) {
	send := func(v any) error { return common.WriteEncryptedMsg(stream, v, sendKey) }
	if len(req.Paths) > common.ShareMaxThumbnails {
		return false, send(common.FSResponse{Err: fmt.Sprintf("at most %d paths", common.ShareMaxThumbnails)})
	}
	if err := send(common.FSResponse{OK: true}); err != nil {
		return false, err
	}

	ready := make(chan common.ShareStreamed)
	var wg sync.WaitGroup
	for _, relPath := range req.Paths {
		path, err := shareFile(record, relPath)
		if err != nil {
			continue
		}
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			continue
		}
		wg.Add(1)
		common.SafeGo(func() {
			defer wg.Done()
			if thumb := d.thumbnails.get(path); thumb != "" {
				ready <- common.ShareStreamed{RelPath: relPath, Thumbnail: thumb}
			}
		})
	}
	common.SafeGo(func() { wg.Wait(); close(ready) })

	sent := false
	var sendErr error
	for thumb := range ready {
		// After a failed send, the rest are still taken (and cached), so no maker is left blocked.
		if sendErr == nil {
			if sendErr = send(thumb); sendErr == nil {
				sent = true
			}
		}
	}
	if sendErr != nil {
		return sent, sendErr
	}
	return sent, send(common.ShareStreamed{Done: true})
}

// serveShareRead serves one byte range of a shared file, and reports whether any of it was sent.
// Like quicServeReadOnce, it returns an error only when the stream should end.
func serveShareRead(stream net.Conn, record *shareRecord, req common.FSRequest, sendKey []byte) (bool, error) {
	fail := func(message string) (bool, error) {
		return false, common.WriteEncryptedMsg(stream, common.FSResponse{Err: message}, sendKey)
	}
	path, err := shareFile(record, req.RelPath)
	if err != nil {
		return fail(err.Error())
	}
	f, err := os.Open(path) //nolint:gosec // checked by shareFile
	if err != nil {
		return fail(withoutPath(err).Error())
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return fail("not a file")
	}
	if req.Offset < 0 || req.Length < 0 || req.Offset+req.Length > info.Size() {
		return fail("range outside the file")
	}
	if err := common.WriteEncryptedMsg(stream, common.FSResponse{OK: true}, sendKey); err != nil {
		return false, err
	}
	err = common.CopyEncrypted(stream, io.NewSectionReader(f, req.Offset, req.Length), req.Length, sendKey, nil)
	return req.Length > 0, err
}

func signedByRecipient(open common.ShareOpenMsg, recipientKeys []string) bool {
	if !slices.Contains(recipientKeys, open.ClientKey) {
		return false
	}
	key, err := hex.DecodeString(open.ClientKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return false
	}
	return ed25519.Verify(key, common.ShareClientSigned(open.ShareID, open.PublicKey), open.ClientSignature)
}

// begin starts or joins key's download. Its first stream asks the share service, which counts it.
func (s *shares) begin(key shareDownloadKey, authid string) (*shareDownload, error) {
	s.mu.Lock()
	if download := s.downloads[key]; download != nil && time.Now().Before(download.expires) {
		download.active++
		s.mu.Unlock()
		return download, nil
	}
	s.mu.Unlock()

	cloud, _, err := s.cloudSession()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), shareHandshakeTimeout)
	defer cancel()
	// ponytail: two first streams of one session at once are counted twice; browsers open one first.
	result := cloud.Call(common.ProcedureShareAuthorize).Args(key.shareID, authid).SendContext(ctx)
	if result.Err != nil {
		return nil, result.Err
	}
	var authorized struct {
		RecipientKeys []string `json:"recipient_keys"`
	}
	if err := xconn.NewValue(firstArg(result)).Decode(&authorized); err != nil {
		return nil, err
	}
	download := &shareDownload{
		expires:       time.Now().Add(common.ShareDownloadLimit),
		recipientKeys: authorized.RecipientKeys,
		active:        1,
	}
	s.mu.Lock()
	s.downloads[key] = download
	s.mu.Unlock()
	return download, nil
}

func (s *shares) served(download *shareDownload) {
	s.mu.Lock()
	download.served = true
	s.mu.Unlock()
}

// end ends one of a download's streams. A download that sent nothing is given back, so a failed
// start doesn't use one up; one that sent anything stays counted, or stopping just short of the
// end could download a share any number of times.
func (s *shares) end(key shareDownloadKey, download *shareDownload) {
	s.mu.Lock()
	download.active--
	release := download.active == 0 && !download.served && !download.released
	if release {
		download.released = true
		if s.downloads[key] == download {
			delete(s.downloads, key)
		}
	}
	s.mu.Unlock()
	if !release {
		return
	}
	cloud, _, err := s.cloudSession()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), shareHandshakeTimeout)
	defer cancel()
	if result := cloud.Call(common.ProcedureShareRelease).Args(key.shareID).SendContext(ctx); result.Err != nil {
		log.Printf("shares: release %s: %v", key.shareID, result.Err)
	}
}

// sessionLeft forgets the downloads of a session that left.
func (s *shares) sessionLeft(session uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key := range s.downloads {
		if key.session == session {
			delete(s.downloads, key)
		}
	}
}
