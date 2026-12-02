package deskconn

import (
	"errors"
	"fmt"
	"strings"

	"github.com/xconnio/xconn/bindings/go"
)

// Notify shows title and body on machine, by name, alias or ID, as the signed in user, and
// returns the name of the machine it reached.
func Notify(cfgDirectory, machine, title, body string) (string, error) {
	c, err := currentCloud()
	if err != nil {
		return "", err
	}
	target, err := ManagedMachine(machine, cfgDirectory)
	if err != nil {
		return "", err
	}
	session, err := ConnectCloudRealm(cfgDirectory)
	if err != nil {
		if strings.Contains(err.Error(), ErrAuthenticationFailed) {
			_ = RemoveCredentialsFiles(cfgDirectory)
			return "", fmt.Errorf("invalid credentials, please login again")
		}
		return "", err
	}
	defer func() { _ = session.Leave() }()

	name, err := c.Notify(session, target.Authid, title, body)
	if err != nil {
		return "", notifyError(err)
	}
	if name == "" {
		name = target.Name
	}
	return name, nil
}

// notifyError is err, from sending a notification, as the user should read it: the message the
// service gave, without its URI.
func notifyError(err error) error {
	var wampErr *xconn.Error
	if !errors.As(err, &wampErr) {
		return err
	}
	var parts []string
	for _, arg := range wampErr.Args {
		if text, ok := arg.(string); ok && text != "" {
			parts = append(parts, text)
		}
	}
	if len(parts) == 0 {
		return err
	}
	return errors.New(strings.Join(parts, ": "))
}
