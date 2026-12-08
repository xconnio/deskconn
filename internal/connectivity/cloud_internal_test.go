package connectivity

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResourceDeleted(t *testing.T) {
	require.True(t, resourceDeleted(errors.New("xconn: failed to join: io.xconn.error.resource_not_found")))
	require.False(t, resourceDeleted(errors.New("xconn: failed to join: wamp.error.authentication_failed")),
		"a sign-in the router couldn't check isn't a removal")
	require.False(t, resourceDeleted(nil))
}
