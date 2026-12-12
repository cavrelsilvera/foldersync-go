package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Windows errors from a network folder (\\server\share).
const (
	errRemoteNotListening = 51   // ERROR_REM_NOT_LIST
	errBadNetPath         = 53   // ERROR_BAD_NETPATH
	errUnexpectedNet      = 59   // ERROR_UNEXP_NET_ERR
	errNetNameDeleted     = 64   // ERROR_NETNAME_DELETED
	errBadNetName         = 67   // ERROR_BAD_NET_NAME
	errSemTimeout         = 121  // ERROR_SEM_TIMEOUT
	errSessionConflict    = 1219 // ERROR_SESSION_CREDENTIAL_CONFLICT
	errNetUnreachable     = 1231 // ERROR_NETWORK_UNREACHABLE
	errHostUnreachable    = 1232 // ERROR_HOST_UNREACHABLE
	errLogonFailure       = 1326 // ERROR_LOGON_FAILURE
	errAccountRestricted  = 1327 // ERROR_ACCOUNT_RESTRICTION
	errBadNetResp         = 58   // ERROR_BAD_NET_RESP
)

// networkPath reports whether p is on a share: \\server\share or \\?\UNC\...
func networkPath(p string) bool {
	return strings.HasPrefix(p, `\\`) && !strings.HasPrefix(p, `\\?\`) && !strings.HasPrefix(p, `\\.\`) ||
		strings.HasPrefix(strings.ToUpper(p), `\\?\UNC\`)
}

// onShare reports whether p is a network path or on a mapped network drive.
func onShare(p string) bool { return networkPath(p) || networkDrive(p) }

// shareName is \\server\share of a network path, or the drive (Z:) of a
// mapped network drive, for messages.
func shareName(p string) string {
	if !networkPath(p) {
		if v := filepath.VolumeName(p); v != "" {
			return v
		}
	}
	rest := strings.TrimPrefix(p, `\\`)
	if strings.HasPrefix(strings.ToUpper(p), `\\?\UNC\`) {
		rest = p[len(`\\?\UNC\`):]
	}
	parts := strings.SplitN(rest, `\`, 3)
	if len(parts) >= 2 {
		return `\\` + parts[0] + `\` + parts[1]
	}
	return p
}

// describeShareError explains failures to reach or sign in to a network
// folder. Windows signs in with the current user, the same as File Explorer.
func describeShareError(err error, p string) (Friendly, bool) {
	switch {
	case friendlyErrnoIs(err, errBadNetPath, errBadNetName, errRemoteNotListening, errUnexpectedNet, errNetNameDeleted,
		errSemTimeout, errNetUnreachable, errHostUnreachable, errBadNetResp):
		return friendlyMessage(
			fmt.Sprintf("FolderSync can't reach the network folder %s.", shareName(p)),
			"Check that the computer sharing it is on and connected, and that the share name is right. Nothing was changed; FolderSync tries again on the next sync.",
		), true
	case friendlyErrnoIs(err, errLogonFailure, errAccountRestricted, errSessionConflict):
		return friendlyMessage(
			fmt.Sprintf("Windows couldn't sign in to the network folder %s.", shareName(p)),
			"Open it once in File Explorer and sign in, then sync again. FolderSync uses the same Windows sign-in.",
		), true
	case onShare(p) && (friendlyErrnoIs(err, 5) || errors.Is(err, os.ErrPermission)):
		hint := "Ask the owner of the share for access, then sync again."
		if strings.HasSuffix(shareName(p), "$") {
			hint = "Shares like C$ or D$ need an administrator account on that computer. Use a regular share, or sign in to Windows with an administrator account there."
		}
		return friendlyMessage(fmt.Sprintf("Your Windows account isn't allowed to use %s.", shareName(p)), hint), true
	case onShare(p) && errors.Is(err, os.ErrNotExist):
		return friendlyMessage(
			fmt.Sprintf("%s doesn't exist on the network folder %s.", p, shareName(p)),
			"Check the path in the pair, or whether the folder was moved on that computer.",
		), true
	}
	return Friendly{}, false
}
