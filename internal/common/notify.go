package common

// NotifyArgs is a notification to show on a machine (ProcedureNotify): its title, which
// defaults to Deskconn, and its body, one of them at least; and the machine it's from.
type NotifyArgs struct {
	Title   string `json:"title,omitempty"`
	Body    string `json:"body,omitempty"`
	Machine string `json:"machine,omitempty"`
}
