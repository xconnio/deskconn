package userd_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/notify"
	"github.com/xconnio/deskconn/internal/userd"
)

func TestNotificationsNeedADisplay(t *testing.T) {
	server := userd.NewDeskconn(false, t.TempDir())

	err := server.ShowNotification(context.Background(), notify.Notification{Body: "hi", Sender: "user@example.com"})

	require.ErrorIs(t, err, notify.ErrNoDisplay)
}
