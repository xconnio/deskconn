package common

// MachineVersion is the deskconn version a machine runs, and its update, if one was started.
type MachineVersion struct {
	Version string `json:"version"`
	// CanUpdate is whether the daemon can update itself: only as the service install.sh sets up,
	// which restarts it on the new version.
	CanUpdate bool `json:"can_update"`
	// Update is the update under way, or the last one if it failed. One that succeeded leaves
	// none: the daemon is then a new one.
	Update *MachineUpdate `json:"update,omitempty"`
}

// MachineUpdate is how an update to Version is going.
type MachineUpdate struct {
	State   UpdateState `json:"state"`
	Version string      `json:"version"`
	// Error is why it failed, in UpdateFailed.
	Error string `json:"error,omitempty"`
}

type UpdateState string

const (
	UpdateInstalling UpdateState = "updating"
	UpdateRestarting UpdateState = "restarting"
	UpdateFailed     UpdateState = "failed"
)
