package userd_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/notify"
	"github.com/xconnio/deskconn/internal/userd"
)

func TestNotificationsNeedADisplay(t *testing.T) {
	server := userd.NewDeskconn(false, t.TempDir())

	err := server.ShowNotification(context.Background(), notify.Notification{Body: "hi", Sender: "user@example.com"})

	require.ErrorIs(t, err, notify.ErrNoDisplay)
}

func TestNotificationsSentToTheMachine(t *testing.T) {
	callee, caller := setupRouterAndConnectSessions(t)
	require.NoError(t, userd.NewDeskconn(false, t.TempDir()).Register(callee))
	payload, err := json.Marshal(common.NotifyArgs{Title: "Claude", Body: "Task done"})
	require.NoError(t, err)

	// Only once keys are exchanged, like the machine's other encrypted procedures.
	callResp := caller.Call(common.ProcedureNotify).Args(payload).Execute()
	require.ErrorContains(t, callResp.Err, "call key exchange first")

	enc, err := common.ClientKeyExchange(caller)
	require.NoError(t, err)
	_, err = common.EncryptedCall(caller, common.ProcedureNotify, payload, enc)
	require.ErrorContains(t, err, "com.deskconn.error.notification.no_display")
}
