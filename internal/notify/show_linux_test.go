package notify_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/notify"
)

func TestLinuxBodiesShowAsWritten(t *testing.T) {
	require.Equal(t, "a &lt; b &amp;&amp; c &lt;a href=x&gt;link&lt;/a&gt;",
		notify.MarkupEscaper.Replace("a < b && c <a href=x>link</a>"))
}
