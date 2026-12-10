package deskconn_test

import "github.com/xconnio/deskconn/internal/userd"

// enabledDeskconn is userd.NewDeskconn with every app and feature enabled, as the tests
// that aren't about enabling them need.
func enabledDeskconn(cfgDirectory string) *userd.Deskconn {
	d := userd.NewDeskconn(false, cfgDirectory)
	states := map[string]bool{}
	for _, a := range d.Features().Apps {
		states[a.(map[string]any)["id"].(string)] = true
	}
	if err := d.SetFeatures(states); err != nil {
		panic(err)
	}
	return d
}
