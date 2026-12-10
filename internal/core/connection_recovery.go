package core

import (
	"encoding/xml"
	"errors"
	"io"
	"net"

	"github.com/pkg/sftp"

	"foldersync/internal/config"
	"foldersync/internal/ftps"
)

// ftpServiceClosing is FTP reply 421: the server is closing the session.
const ftpServiceClosing = 421

func isConnectionFailure(err error) bool {
	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		if cause.Error() == "http: server closed idle connection" {
			return true
		}
	}
	var dns *net.DNSError
	var socket *net.OpError
	var network net.Error
	var response *xml.SyntaxError
	return errors.As(err, &dns) || errors.As(err, &socket) ||
		(errors.As(err, &network) && network.Timeout()) ||
		(errors.As(err, &response) && response.Msg == "unexpected EOF") ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, sftp.ErrSSHFxConnectionLost) ||
		errors.Is(err, sftp.ErrSSHFxNoConnection) || ftps.Code(err) == ftpServiceClosing
}

func (a *App) noteConnectionResult(cfg config.Config, pair config.Pair, sum Summary, err error) {
	profile, ok := findConnection(cfg, pair.Protocol(), pair.ConnectionID)
	if !ok {
		return
	}
	key := connectionScope(profile)
	if sum.connectionLost || a.serverUnavailable(pair, err) {
		if a.offlineConnections == nil {
			a.offlineConnections = make(map[string]bool)
		}
		a.offlineConnections[key] = true
	} else if sum.remoteScanned && a.offlineConnections[key] {
		delete(a.offlineConnections, key)
		a.Log(pair.Name, "info", "Connection restored for "+summarizeConnection(profile).Label())
	}
}
