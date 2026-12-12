package notify_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/notify"
	api "github.com/xconnio/xconn/bindings/go"
)

const sender = "user@example.com"

func TestNotifySaysWhyItWasNotShown(t *testing.T) {
	require.Nil(t, notify.ErrorResult(nil, sender))
	for err, uri := range map[error]string{
		notify.ErrNoDisplay:                  "com.deskconn.error.notification.no_display",
		errors.New("the desktop refused it"): "com.deskconn.error.notification.failed",
	} {
		result := notify.ErrorResult(err, sender)
		var wampErr *api.Error
		require.ErrorAs(t, result.Err, &wampErr)
		require.Equal(t, uri, wampErr.URI)
	}
}
