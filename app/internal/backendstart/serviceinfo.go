package backendstart

import (
	"context"
	"errors"
)

// ErrServiceInstalled is the refusal when a login service already owns the
// default profile. Callers such as `hush setup` match it instead of text.
var ErrServiceInstalled = errors.New("a Hush service already owns this profile; run 'hush service status'")

// ServiceInfo separates the launch-ownership claim from a complete service
// pinned to the running executable. A partial or stale installation is not
// ready for setup, even though its claim still blocks standalone launchers.
type ServiceInfo struct {
	Status    ServiceStatus `json:"status"`
	Claimed   bool          `json:"claimed"`
	Installed bool          `json:"installed"`
}

// ServiceState reports the service status plus the installed flag, using the
// same probes as 'hush service status --json'.
func ServiceState(ctx context.Context) (ServiceInfo, error) {
	s, err := servicePaths()
	if err != nil {
		return ServiceInfo{}, err
	}
	var info ServiceInfo
	installation, err := s.installation()
	if err != nil {
		return ServiceInfo{}, err
	}
	info.Claimed = installation.claimed
	info.Installed = installation.claimed && installation.definition && installation.current
	status, err := serviceStatus(ctx, s)
	if err != nil {
		return ServiceInfo{}, err
	}
	info.Status = status
	return info, nil
}

// Standalone reports whether the default profile socket answers hello as a
// Hush-managed backend: a backend the service install will ask to stop
// through the runtime stop handshake before claiming the profile. An absent
// or refusing listener is not a blocker. A socket that answers something
// other than hello is reported as a problem.
func Standalone(ctx context.Context) (running bool, socket string, err error) {
	agent, err := hushDirectory()
	if err != nil {
		return false, "", err
	}
	socket = profileSocket(agent)
	running, err = standaloneAt(ctx, socket)
	if err != nil {
		return false, socket, errors.New("the default profile socket does not answer as a Hush backend: " + err.Error())
	}
	return running, socket, nil
}
