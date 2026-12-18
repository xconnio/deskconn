package common

import "time"

// Shares: a file, folder or secret on a machine, downloaded through share.deskconn.com while the
// machine is online. The cloud service (deskconn-services) keeps who may download what and
// when; the content never leaves the machine except to a downloader.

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
	// ProcedureShareRemove takes a share ID, as is or encrypted (JSON): the machine stops serving it.
	ProcedureShareRemove = ProcedureAdminPrefix + "share.remove"
)

// Served by the account service: the machine calls authorize, release and sync in its own
// realm, which the router forwards; the CLI calls the rest.
const (
	ProcedureShareCreate    = "com.deskconn.share.create"
	ProcedureShareList      = "com.deskconn.share.list"
	ProcedureShareRevoke    = "com.deskconn.share.revoke"
	ProcedureShareAuthorize = "com.deskconn.share.authorize"
	ProcedureShareRelease   = "com.deskconn.share.release"
	ProcedureShareSync      = "com.deskconn.share.sync"
)

const (
	ShareContentTypeFile   = "file"
	ShareContentTypeFolder = "folder"
	ShareContentTypeSecret = "secret"

	// RoleShareGuest is the caller role of a share's downloaders on the machine realm.
	RoleShareGuest = "share:guest"
)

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
	// NotAfter is when the share ends: the machine forgets it then, secret and all, without
	// waiting to hear from the share service.
	NotAfter time.Time `json:"not_after,omitzero"`
	// Visible are the keys of a secret's KEY=value lines whose values aren't hidden at first.
	Visible []string `json:"visible,omitempty"`
}

// ShareAdded is the machine's answer to ShareAdd: what it will serve. Size is -1 for a folder
// too big to add up.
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
	ShareMaxThumbnails  int  = 100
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
	// Visible is ShareAdd's: the share site hides every other value until asked.
	Visible []string `json:"visible,omitempty"`
}
