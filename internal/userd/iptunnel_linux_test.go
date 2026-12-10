package userd_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/common"
	"github.com/xconnio/deskconn/internal/userd"
)

// desk vpn serve is refused while the vpn feature is off.
func TestVPNServeNeedsTheFeature(t *testing.T) {
	callee, caller := setupManager(t)
	d := userd.NewDeskconn(false, t.TempDir())
	require.NoError(t, callee.Register(common.ProcedureProxyVPNStart, userd.ProxyVPNStartHandler(d)).Send().Err)

	start := func() error {
		return caller.Call(common.ProcedureProxyVPNStart).Arg("/nonexistent/vpn-helper.sock").Send().Err
	}
	require.ErrorContains(t, start(), "vpn is disabled")

	require.NoError(t, d.SetFeatures(map[string]bool{"vpn": true}))
	err := start()
	require.Error(t, err) // no helper at that path
	require.NotContains(t, err.Error(), "disabled")
}
