// Package remote defines the file operations shared by server transports.
package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

var ErrNotFound = errors.New("not found on the server")

// ErrAuthFailed matches a sign-in the server rejected (bad user name or
// password). Callers must not retry it: repeated attempts can lock the account.
var ErrAuthFailed = errors.New("the server rejected the user name or password")

type Entry struct {
	Path, Name  string
	IsDir       bool
	Unsupported bool
	Size        int64
	ModTime     time.Time
	ETag, Stamp string
}

func NormVersion(v string) string { return strings.TrimPrefix(strings.TrimSpace(v), "W/") }

func (e Entry) Version() string {
	if e.ETag != "" {
		return NormVersion(e.ETag)
	}
	return fmt.Sprintf("%d-%d", e.Size, e.ModTime.Unix())
}

type Client interface {
	Close()
	List(context.Context, string) ([]Entry, error)
	Stat(context.Context, string) (Entry, error)
	Put(context.Context, string, io.Reader, int64, time.Time) error
	Get(context.Context, string) (io.ReadCloser, int64, error)
	Mkcol(context.Context, string) error
	MkcolAll(context.Context, string) error
	Move(context.Context, string, string) error
	MoveNew(context.Context, string, string) error
	Delete(context.Context, string) error
}

// DateStamper is implemented by transports that carry a separate date record.
type DateStamper interface {
	SetStamp(context.Context, string, string) error
}

// Resumable transfers use private temporary files and offsets from their current size.
type Resumable interface {
	ResumeScope() string
	PutPartial(context.Context, string, io.ReadSeeker, int64, time.Time, func(int64)) (int64, error)
	GetFrom(context.Context, string, int64) (io.ReadCloser, int64, error)
}

// Reconnector replaces a lost session. Generation identifies the session an
// operation used, so concurrent callers reconnect only once per lost session.
type Reconnector interface {
	Generation() uint64
	Reconnect(context.Context, uint64) error
}

// SpaceReporter reports the free space in a server folder. ok is false when
// the server cannot tell.
type SpaceReporter interface {
	FreeSpace(dir string) (free int64, ok bool, err error)
}
