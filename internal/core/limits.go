package core

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"sync"

	"foldersync/internal/config"
	"foldersync/internal/remote"
)

type connectionLimit struct{ upload, download remote.Limiter }

// connectionLimits holds one pair of limiters per saved connection, so every
// pair that runs on the connection shares its bandwidth limit.
type connectionLimits struct {
	mu sync.Mutex
	m  map[string]*connectionLimit
}

func limitKBps(profile config.Connection) int {
	switch profile.Protocol {
	case config.ProtocolSFTP:
		return profile.SFTP.LimitKBps
	case config.ProtocolFTP:
		return profile.FTP.LimitKBps
	case config.ProtocolNetwork:
		return 0 // no bandwidth limit for network folders
	}
	return profile.WebDAV.LimitKBps
}

func checkLimit(kbps int) error {
	if kbps < 0 || kbps > config.MaxLimitKBps {
		return errors.New("enter a bandwidth limit of 0 (full bandwidth) or more")
	}
	return nil
}

// limiters returns the connection's upload and download limiters, set to
// the saved limit. A running transfer follows a changed limit at once.
func (a *App) limiters(profile config.Connection) (upload, download *remote.Limiter) {
	a.limits.mu.Lock()
	defer a.limits.mu.Unlock()
	if a.limits.m == nil {
		a.limits.m = map[string]*connectionLimit{}
	}
	key := profile.Protocol + "\x00" + profile.ID
	l := a.limits.m[key]
	if l == nil {
		l = &connectionLimit{}
		a.limits.m[key] = l
	}
	rate := int64(limitKBps(profile)) << 10
	l.upload.SetRate(rate)
	l.download.SetRate(rate)
	return &l.upload, &l.download
}

// ParseLimitMiB reads a bandwidth limit typed in MiB/s. Empty or 0 is full
// bandwidth. The result is in KiB/s.
func ParseLimitMiB(text string) (int, error) {
	text = strings.TrimSpace(strings.ReplaceAll(text, ",", "."))
	if text == "" {
		return 0, nil
	}
	value, err := strconv.ParseFloat(text, 64)
	if err != nil || value < 0 || value*1024 > config.MaxLimitKBps {
		return 0, errors.New("enter the bandwidth limit in MiB/s as a number, or leave it empty for full bandwidth")
	}
	kbps := int(math.Round(value * 1024))
	if value > 0 && kbps == 0 {
		kbps = 1
	}
	return kbps, nil
}

// FormatLimitMiB is the text ParseLimitMiB reads back; empty for full bandwidth.
func FormatLimitMiB(kbps int) string {
	if kbps <= 0 {
		return ""
	}
	return strconv.FormatFloat(float64(kbps)/1024, 'f', -1, 64)
}
