package share

import (
	"bytes"
	"encoding/hex"
	"testing"

	"github.com/xconnio/deskconn/internal/common"
)

// The vectors in deskconn-services' docs/shares.md (and its tests/test_share_keys.py).
func TestShareKeyVectors(t *testing.T) {
	secret := make([]byte, 32)
	id := make([]byte, 16)
	for i := range secret {
		secret[i] = byte(i)
	}
	for i := range id {
		id[i] = byte(0xa0 + i)
	}

	token := LinkToken(id, secret)
	if token != "oKGio6SlpqeoqaqrrK2urwABAgMEBQYHCAkKCwwNDg8QERITFBUWFxgZGhscHR4f" {
		t.Fatalf("token %s", token)
	}
	gotID, gotSecret, err := ParseLinkToken(token)
	if err != nil || !bytes.Equal(gotID, id) || !bytes.Equal(gotSecret, secret) {
		t.Fatalf("parse token: %v", err)
	}
	if ID(id) != "oKGio6SlpqeoqaqrrK2urw" {
		t.Fatalf("share id %s", ID(id))
	}

	keys, err := DeriveKeys(secret)
	if err != nil {
		t.Fatal(err)
	}
	if keys.Ticket != "cpgYcwIQ-_HowGvRJhaOkuWyG8YL1JL07WCGAdYgqC0" {
		t.Fatalf("ticket %s", keys.Ticket)
	}
	if keys.AuthTokenHash != "f015fdcfef4983f51ab7b23e460a78e5966854cb60a73ac5929794fe75f766e9" {
		t.Fatalf("hash %s", keys.AuthTokenHash)
	}
	if hex.EncodeToString(keys.ContentKey) != "eb884a7bcf4110ef71d3d22189938cc71cdc037184af105b2cb1fdf4c100e9c1" {
		t.Fatalf("content key %x", keys.ContentKey)
	}

	shared := bytes.Repeat([]byte{0x11}, 32)
	send, receive, err := streamKeys(shared, keys.ContentKey, "frontendToBackend", "backendToFrontend")
	if err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(send) != "29f49eef44055eedcad5a23a2407d57a157bf81443e8f4f39a46b775d8266eab" ||
		hex.EncodeToString(receive) != "15af2630fb12c0bb4319723a1bb2bcd93d9449e8fc8c0d00ff1b938613d34c50" {
		t.Fatalf("stream keys %x %x", send, receive)
	}

	if _, _, err := ParseLinkToken(token[:40]); err == nil {
		t.Fatal("short token parsed")
	}
}

func TestShareKeyExchange(t *testing.T) {
	contentKey := bytes.Repeat([]byte{7}, 32)
	clientPublic, clientPrivate, err := common.CreateX25519KeyPair()
	if err != nil {
		t.Fatal(err)
	}
	serverPublic, serverSend, serverReceive, err := ServerKeyExchange(clientPublic, contentKey)
	if err != nil {
		t.Fatal(err)
	}
	clientSend, clientReceive, err := ClientKeyExchange(clientPrivate, serverPublic, contentKey)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(clientSend, serverReceive) || !bytes.Equal(clientReceive, serverSend) {
		t.Fatal("keys differ")
	}
	// Without the link's content key, the keys don't match.
	wrongSend, _, _ := ClientKeyExchange(clientPrivate, serverPublic, nil)
	if bytes.Equal(wrongSend, serverReceive) {
		t.Fatal("keys match without the content key")
	}
}

// One in 64 random IDs would start with "-", which desk share --revoke would take for a flag.
func TestNewShareIDNeverLooksLikeAFlag(t *testing.T) {
	for range 2000 {
		id, err := NewID()
		if err != nil {
			t.Fatal(err)
		}
		if len(id) != idSize || ID(id)[0] == '-' {
			t.Fatalf("share ID %q", ID(id))
		}
	}
}
