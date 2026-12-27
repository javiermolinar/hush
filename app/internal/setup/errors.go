// Package setup implements the local-profile installer steps the macOS setup
// wizard drives through `hush setup`. It never selects another socket or
// profile: every step acts on the default local Hush profile only.
//
// Errors carry a stable machine-readable code (see Error) so a frontend can map
// each failure to its own wording without parsing English.
package setup

import (
	"encoding/json"
	"fmt"
	"io"
)

// Stable error codes. Never renumber or rename one; add new codes instead.
const (
	CodeUnsupportedPlatform  = "unsupported_platform"
	CodeUnsetSocket          = "unset_hush_socket"
	CodeBadArguments         = "bad_arguments"
	CodeNoHome               = "no_home_directory"
	CodeAppNotInApplications = "app_not_in_applications"
	CodeAppOnImage           = "app_on_mounted_image"
	CodeAppTranslocated      = "app_translocated"
	CodeForeignCommand       = "foreign_command"
	CodeSelfLink             = "self_link"
	CodeNotWritable          = "not_writable"
	CodeUnsupportedShell     = "unsupported_shell"
	CodeShellFileUnparsable  = "shell_file_unparsable"
	CodeShellFileUnreadable  = "shell_file_unreadable"
	CodeShellFileUnwritable  = "shell_file_unwritable"
	CodeShellProbeFailed     = "shell_probe_failed"
	CodeServiceInstall       = "service_install_failed"
	CodeServiceStatus        = "service_status_failed"
	CodeServiceBusy          = "service_profile_busy"
	CodeBackendNotReady      = "backend_not_ready"
)

// Error is a failure with a stable code and a readable message. The JSON form
// is {"error": CODE, "message": TEXT}, the shape the macOS app already parses
// from the backend.
type Error struct {
	Code    string `json:"error"`
	Message string `json:"message"`
	// Detail is optional and never required to display the failure.
	Detail string `json:"detail,omitempty"`
}

func (e *Error) Error() string { return e.Message }

// UnsetSocketError is the refusal when HUSH_SOCKET selects another listener:
// setup only ever acts on the default local profile.
func UnsetSocketError() *Error {
	return failure(CodeUnsetSocket, "setup controls the local Hush profile; unset HUSH_SOCKET")
}

func failure(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// WriteError prints err as one JSON object on out when it is a setup Error.
// Other errors are returned wrapped so the caller keeps the normal path.
func WriteError(out io.Writer, err error) bool {
	setupErr, ok := err.(*Error)
	if !ok {
		return false
	}
	_ = json.NewEncoder(out).Encode(setupErr)
	return true
}
