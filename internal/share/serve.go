package share

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/xconn/bindings/go"
)

// listBatch is how many directory entries are read, and sent, at a time.
const listBatch = 256

// serveList answers one list request: the entries of one folder in the shared folder, named
// as reads name them, streamed as the directory is read, so a folder of any size is listed without
// holding it whole. Like serveRead, it returns an error only when the stream should end.
func serveList(stream net.Conn, record *Record, req common.FSRequest, sendKey []byte) error {
	send := func(v any) error { return common.WriteEncryptedMsg(stream, v, sendKey) }
	if record.ContentType != common.ShareContentTypeFolder {
		return send(common.FSResponse{Err: "not a folder"})
	}
	dir, err := openFile(record, req.RelPath)
	if err != nil {
		return send(common.FSResponse{Err: err.Error()})
	}
	defer dir.Close()
	path := dir.Name()
	if info, err := dir.Stat(); err != nil || !info.IsDir() {
		return send(common.FSResponse{Err: "not a folder"})
	}
	if err := send(common.FSResponse{OK: true}); err != nil {
		return err
	}

	base, denied := filepath.Dir(record.Path), homeDenied()
	for {
		dirEntries, err := dir.ReadDir(listBatch)
		entries := make([]common.TransferManifestEntry, 0, len(dirEntries))
		for _, entry := range dirEntries {
			// An entry that went away meanwhile is left out.
			if served, ok, err := folderEntry(base, filepath.Join(path, entry.Name()), entry, denied); ok && err == nil {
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

// serveRead serves one byte range of a shared file, and reports whether any of it was sent.
// Like quicServeReadOnce, it returns an error only when the stream should end.
func serveRead(stream net.Conn, record *Record, req common.FSRequest, sendKey []byte) (bool, error) {
	fail := func(message string) (bool, error) {
		return false, common.WriteEncryptedMsg(stream, common.FSResponse{Err: message}, sendKey)
	}
	f, err := openFile(record, req.RelPath)
	if err != nil {
		return fail(err.Error())
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return fail("not a file")
	}
	if req.Offset < 0 || req.Length < 0 || req.Offset > info.Size() || req.Length > info.Size()-req.Offset {
		return fail("range outside the file")
	}
	if err := common.WriteEncryptedMsg(stream, common.FSResponse{OK: true, Size: info.Size()}, sendKey); err != nil {
		return false, err
	}
	// Served once a byte is written: a read that fails before any is sent uses nothing up.
	sent := &countingWriter{w: stream}
	err = common.CopyEncrypted(sent, io.NewSectionReader(f, req.Offset, req.Length), req.Length, sendKey, nil)
	return sent.n > 0, err
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func signedByRecipient(open common.ShareOpenMsg, recipientKeys []string) bool {
	if !slices.Contains(recipientKeys, open.ClientKey) {
		return false
	}
	key, err := hex.DecodeString(open.ClientKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return false
	}
	return ed25519.Verify(key, ClientSigned(open.ShareID, open.PublicKey), open.ClientSignature)
}

// stallConn fails a write the other end hasn't taken for an idle timeout.
type stallConn struct{ net.Conn }

func (c stallConn) Write(p []byte) (int, error) {
	_ = c.SetWriteDeadline(time.Now().Add(common.FileStreamSessionIdleTimeout))
	return c.Conn.Write(p)
}

// Host is what serving a share needs of the daemon.
type Host struct {
	// FilesEnabled errs while the Files app is turned off: files and folders aren't served then.
	FilesEnabled func() error
	// Thumbnail is an image, video or PDF's thumbnail (base64 JPEG), or "".
	Thumbnail func(path string) string
}

// Serve serves one share.open stream of a downloader's session (as authid): the handshake, the
// share's content, then its read, list and thumbnails requests until the stream ends.
func (s *Store) Serve(stream net.Conn, session uint64, authid string, host Host) {
	_ = stream.SetDeadline(time.Now().Add(handshakeTimeout))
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
		refuse(ErrNotFound, "share not found")
		return
	}
	if len(open.PublicKey) != 32 {
		refuse(common.ErrInvalidArgument, "invalid public key")
		return
	}
	// A folder is browsed with list requests, not sent as a whole.
	content := common.ShareContent{
		ContentType: record.ContentType, Name: record.Name, Size: max(record.Size, 0), Secret: record.Secret,
		Visible: record.Visible,
	}
	if record.ContentType != common.ShareContentTypeSecret {
		// Not not_authorized: the downloader would be told the share isn't for them.
		if host.FilesEnabled() != nil {
			refuse(common.ErrOperationFailed, "The sender has turned Files off on that computer, so it can't serve this.")
			return
		}
		// Checked before the download is counted: a share whose path moved can't be served.
		f, err := openFile(record, filepath.Base(record.Path))
		if err != nil {
			refuse(common.ErrOperationFailed, err.Error())
			return
		}
		// A file's size now, not when shared: it may have been edited since.
		info, err := f.Stat()
		_ = f.Close()
		if err != nil {
			refuse(common.ErrOperationFailed, withoutPath(err).Error())
			return
		}
		if record.ContentType == common.ShareContentTypeFile {
			content.Size = info.Size()
		}
	}

	// A named share's downloader proves the key it names before anything is counted: a direct
	// login lets in any key while a named share is served, so the authid alone proves nothing.
	// The share service then counts it only if the key is a recipient's.
	named := record.AuthTokenHash == ""
	clientKey := ""
	if named {
		if !signedByRecipient(open, []string{open.ClientKey}) {
			refuse(common.ErrNotAuthorized, "the key exchange isn't signed by a key of a recipient")
			return
		}
		clientKey = open.ClientKey
	}
	key := downloadKey{session: session, shareID: record.ID}
	download, err := s.begin(key, authid, clientKey)
	if err != nil {
		var wampErr *xconn.Error
		if errors.As(err, &wampErr) {
			refuse(wampErr.URI, err.Error())
		} else {
			refuse(common.ErrOperationFailed, err.Error())
		}
		return
	}

	if named && !signedByRecipient(open, download.recipientKeys) {
		refuse(common.ErrNotAuthorized, "the key exchange isn't signed by a key of a recipient")
		return
	}
	serverPublic, sendKey, receiveKey, err := ServerKeyExchange(open.PublicKey, record.ContentKey)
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
		reply.Signature = ed25519.Sign(signer, ServerSigned(record.ID, open.PublicKey, serverPublic))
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
		// The 4 hours bound starting requests, not finishing them: a big file on a slow link isn't
		// cut off. One whose downloader stops taking bytes ends.
		_ = stream.SetDeadline(time.Time{})
		stream := stallConn{stream}
		switch req.Op {
		case common.FSOpList:
			// Browsing doesn't use the download up: only a file's bytes do.
			if serveList(stream, record, req, sendKey) != nil {
				return
			}
		case common.FSOpShareThumbnails:
			// Nor do thumbnails, part of browsing; but they show the files, so a share with a download
			// limit has none: a one-time image could be seen any number of times at 480 px.
			if download.limited {
				if common.WriteEncryptedMsg(stream, common.FSResponse{Err: "no thumbnails: the share has a download limit"},
					sendKey) != nil {
					return
				}
			} else if serveThumbnails(stream, record, req, sendKey, host.Thumbnail) != nil {
				return
			}
		case common.FSOpRead:
			served, err := serveRead(stream, record, req, sendKey)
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

// serveThumbnails answers one thumbnails request: a thumbnail of each image, video and PDF of
// req.Paths, sent as each is ready (made once, kept in the cache the Files app uses).
func serveThumbnails(stream net.Conn, record *Record, req common.FSRequest, sendKey []byte,
	thumbnail func(path string) string) error {
	send := func(v any) error { return common.WriteEncryptedMsg(stream, v, sendKey) }
	if len(req.Paths) > common.ShareMaxThumbnails {
		return send(common.FSResponse{Err: fmt.Sprintf("at most %d paths", common.ShareMaxThumbnails)})
	}
	if err := send(common.FSResponse{OK: true}); err != nil {
		return err
	}

	ready := make(chan common.ShareStreamed)
	var wg sync.WaitGroup
	for _, relPath := range req.Paths {
		// ponytail: the thumbnail maker opens path again, after this check; only images, videos
		// and PDFs get one, and the denied folders hold keys. Pass it the open file if that matters.
		path, err := filePath(record, relPath)
		if err != nil {
			continue
		}
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			continue
		}
		wg.Add(1)
		common.SafeGo(func() {
			defer wg.Done()
			if thumb := thumbnail(path); thumb != "" {
				ready <- common.ShareStreamed{RelPath: relPath, Thumbnail: thumb}
			}
		})
	}
	common.SafeGo(func() { wg.Wait(); close(ready) })

	var sendErr error
	for thumb := range ready {
		// After a failed send, the rest are still taken (and cached), so no maker is left blocked.
		if sendErr == nil {
			sendErr = send(thumb)
		}
	}
	if sendErr != nil {
		return sendErr
	}
	return send(common.ShareStreamed{Done: true})
}
