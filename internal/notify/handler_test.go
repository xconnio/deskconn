package notify_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/notify"
	api "github.com/xconnio/xconn/bindings/go"
)

const (
	accountServiceRole = "xconnio:deskconn:cloud:service:account"
	sender             = "user@example.com"
	dataKwarg          = "data"
)

func notifyInvocation(role string, args []any, kwargs map[string]any) *api.Invocation {
	return api.NewInvocation(args, kwargs, map[string]any{"caller_authrole": role})
}

// fromSender is the kwargs of a notification the account service sends from sender.
func fromSender() map[string]any {
	return map[string]any{dataKwarg: map[string]any{"sender": sender}}
}

func requireErrorURI(t *testing.T, result *api.Result, uri string) {
	t.Helper()
	var wampErr *api.Error
	require.ErrorAs(t, result.Err, &wampErr)
	require.Equal(t, uri, wampErr.URI)
}

func TestNotifyShowsWhatTheAccountServiceSends(t *testing.T) {
	var shown []notify.Notification
	handler := notify.Handler(accountServiceRole, func(_ context.Context, n notify.Notification) error {
		shown = append(shown, n)
		return nil
	})

	result := handler(context.Background(), notifyInvocation(accountServiceRole, []any{"Claude", "Task done"},
		fromSender()))

	require.NoError(t, result.Err)
	require.Equal(t, []notify.Notification{{Title: "Claude", Body: "Task done", Sender: sender}}, shown)
}

func TestNotifyRefusesOtherCallers(t *testing.T) {
	handler := notify.Handler(accountServiceRole, func(context.Context, notify.Notification) error {
		t.Fatal("shown a notification from another caller")
		return nil
	})

	// Even one sending what the account service would.
	result := handler(context.Background(), notifyInvocation("xconnio:deskconn:desktop:other", []any{"t", "b"},
		fromSender()))

	requireErrorURI(t, result, "wamp.error.not_authorized")
}

func TestNotifyNeedsItsSender(t *testing.T) {
	handler := notify.Handler(accountServiceRole, func(context.Context, notify.Notification) error {
		t.Fatal("shown a notification with no sender")
		return nil
	})

	for _, kwargs := range []map[string]any{nil, {dataKwarg: map[string]any{}}} {
		result := handler(context.Background(), notifyInvocation(accountServiceRole, []any{"t", "b"}, kwargs))
		requireErrorURI(t, result, "com.deskconn.error.notification.invalid")
	}
	result := handler(context.Background(), notifyInvocation(accountServiceRole, []any{"t"}, nil))
	requireErrorURI(t, result, "com.deskconn.error.notification.invalid")
}

func TestNotifySaysWhyItWasNotShown(t *testing.T) {
	data := fromSender()
	for err, uri := range map[error]string{
		notify.ErrNoDisplay:                  "com.deskconn.error.notification.no_display",
		errors.New("the desktop refused it"): "com.deskconn.error.notification.failed",
	} {
		handler := notify.Handler(accountServiceRole, func(context.Context, notify.Notification) error { return err })

		result := handler(context.Background(), notifyInvocation(accountServiceRole, []any{"t", "b"}, data))

		requireErrorURI(t, result, uri)
	}
}
