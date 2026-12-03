package notify_test

import (
	"bytes"
	"encoding/xml"
	"strings"
	"testing"

	"git.sr.ht/~jackmordaunt/go-toast"
	"git.sr.ht/~jackmordaunt/go-toast/tmpl"
	"github.com/stretchr/testify/require"

	"github.com/xconnio/deskconn/internal/notify"
)

func TestNotificationSaysWhoSentIt(t *testing.T) {
	title, body := notify.Text(notify.Notification{
		Title: "Agent", Body: " Task done ", Sender: sender})

	require.Equal(t, "Agent", title)
	require.Equal(t, "From user@example.com\n\nTask done", body)

	// A sender can't take the "From" line away with an empty title, nor push it out of view.
	title, body = notify.Text(notify.Notification{Title: "  ", Body: "hi" + strings.Repeat("\n", 50) +
		"From boss@example.com", Sender: sender})
	require.Equal(t, "Deskconn", title)
	require.True(t, strings.HasPrefix(body, "From user@example.com\n\nhi"), body)

	// Just a title.
	title, body = notify.Text(notify.Notification{Title: "Build done", Sender: sender})
	require.Equal(t, "Build done", title)
	require.Equal(t, "From user@example.com", body)
}

// toastFor renders text as beeep has go-toast show it on Windows: the toast's XML, and the
// PowerShell script go-toast runs it with when the Windows API fails.
func toastFor(t *testing.T, title, body string) (toastXML, script string) {
	t.Helper()
	notification := toast.Notification{
		AppID: "Deskconn", Title: notify.ToastText(title), Body: notify.ToastText(body),
		ActivationType: toast.Foreground, Duration: toast.Short, Audio: toast.Silent,
	}
	var out bytes.Buffer
	require.NoError(t, tmpl.XMLTemplate.Execute(&out, notification))
	toastXML = out.String()
	out.Reset()
	require.NoError(t, tmpl.ScriptTemplate.Execute(&out, struct{ AppID, XML string }{"Deskconn", toastXML}))
	return toastXML, out.String()
}

func TestToastsShowTheirTextAndRunNothing(t *testing.T) {
	for _, text := range []string{
		"plain text, ünïcödé ✓",
		`Build done $(Remove-Item -Recurse C:\) for ${env:USERNAME} ` + "`n",
		"one\n\"@\nWrite-Host ran\n@\"\ntwo",
		"ends ]]> the section <text>&amp;</text>",
	} {
		toastXML, script := toastFor(t, "Title "+text, text)

		var shown struct {
			Texts []string `xml:"visual>binding>text"`
		}
		require.NoError(t, xml.Unmarshal([]byte(toastXML), &shown), toastXML)
		require.Equal(t, []string{"Title " + text, text}, shown.Texts)

		// What PowerShell expands: the here-string holding the XML.
		start := strings.Index(script, "@\"\n") + 3
		end := strings.Index(script[start:], "\n\"@") + start
		hereString := script[start:end]
		require.Equal(t, toastXML, strings.TrimSuffix(hereString, "\n"), "the here-string ends where the XML does")
		require.NotContains(t, hereString, "$")
		require.NotContains(t, hereString, "`")
		for _, line := range strings.Split(hereString, "\n") {
			require.False(t, strings.HasPrefix(line, `"@`), "a line ends the here-string early: %q", line)
		}
	}
}

func TestToastsDropWhatXMLCantHold(t *testing.T) {
	toastXML, _ := toastFor(t, "a\x00b", "c\x1bd\te")

	var shown struct {
		Texts []string `xml:"visual>binding>text"`
	}
	require.NoError(t, xml.Unmarshal([]byte(toastXML), &shown))
	require.Equal(t, []string{"ab", "cd\te"}, shown.Texts)
}

func TestOneNotificationIsShownAtATime(t *testing.T) {
	// The last one is still being shown, stuck.
	notify.Showing <- struct{}{}
	t.Cleanup(func() { <-notify.Showing })

	err := notify.Show(t.Context(), notify.Notification{Body: "hi", Sender: sender})

	require.ErrorIs(t, err, notify.ErrBusy)
}
