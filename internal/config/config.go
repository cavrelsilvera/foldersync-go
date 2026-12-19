// Package config holds the persisted settings of the app.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	ProtocolWebDAV = "webdav"
	ProtocolSFTP   = "sftp"
	ProtocolFTP    = "ftp" // FTP with explicit TLS (AUTH TLS); plain FTP is not offered
	// ProtocolNetwork is a folder this computer opens directly: a network
	// share, a mapped drive or a mounted share, with the signed-in user's access.
	ProtocolNetwork = "network"

	DirTwoWay   = "two-way"
	DirUpload   = "upload"
	DirDownload = "download"

	ModeCopy       = "copy"
	ModeMirror     = "mirror"
	ModeUploadOnce = "upload-once"

	ConflictKeepBoth = "keep-both"
	ConflictNewest   = "newest"
	ConflictLocal    = "local"
	ConflictRemote   = "remote"
	ConflictSkip     = "skip"
)

type Server struct {
	URL          string        `json:"url"`
	Username     string        `json:"username"`
	PinnedSHA256 string        `json:"pinnedSha256"`     // hex SHA-256 of the approved server certificate, empty = system trust
	AllowExpired bool          `json:"allowExpired"`     // use the approved certificate outside its validity dates
	Pinned       *PinnedCert   `json:"pinned,omitempty"` // what was approved, for display
	Proxy        ProxySettings `json:"proxy,omitzero"`
	LimitKBps    int           `json:"limitKBps,omitempty"` // bandwidth limit per direction in KiB/s; 0 = full bandwidth
}

// MaxLimitKBps is the largest bandwidth limit a connection accepts.
const MaxLimitKBps = 100 << 20

const (
	ProxySystem = "system"
	ProxyManual = "manual"
)

// ProxySettings routes WebDAV through an HTTP proxy. The proxy password is
// stored with the secret package, never here.
type ProxySettings struct {
	Mode     string `json:"mode,omitempty"` // "" = HTTPS_PROXY environment only, ProxySystem or ProxyManual
	Host     string `json:"host,omitempty"`
	Port     int    `json:"port,omitempty"`
	Username string `json:"username,omitempty"`
}

// PinnedCert records which certificate the user approved, and when.
type PinnedCert struct {
	Subject    string    `json:"subject"`
	Issuer     string    `json:"issuer"`
	NotBefore  time.Time `json:"notBefore"`
	NotAfter   time.Time `json:"notAfter"`
	ApprovedAt time.Time `json:"approvedAt"`
	Reasons    []string  `json:"reasons"` // why it needed approval, e.g. self-signed
}

type SFTPServer struct {
	Address     string `json:"address"`
	Username    string `json:"username"`
	Fingerprint string `json:"fingerprint"`
	// NoUploadResume is set when the server refused to reopen a partial upload.
	NoUploadResume bool `json:"noUploadResume,omitempty"`
	// LimitKBps is the bandwidth limit per direction in KiB/s; 0 = full bandwidth.
	LimitKBps int `json:"limitKBps,omitempty"`
}

// FTPServer is an FTP server reached with explicit TLS. Its certificate is
// checked like a WebDAV server's: Windows trust, or one approved certificate.
type FTPServer struct {
	Address      string      `json:"address"` // host:port
	Username     string      `json:"username"`
	PinnedSHA256 string      `json:"pinnedSha256"`
	AllowExpired bool        `json:"allowExpired"`
	Pinned       *PinnedCert `json:"pinned,omitempty"`
	// LimitKBps is the bandwidth limit per direction in KiB/s; 0 = full bandwidth.
	LimitKBps int `json:"limitKBps,omitempty"`
}

// NetworkFolder is the folder a network connection maps the server path / to:
// \\server\share\folder, a mapped drive folder such as Z:\backup, or on Linux
// a mount path. It has no sign-in of its own.
type NetworkFolder struct {
	Path string `json:"path"`
}

type Connection struct {
	ID       string        `json:"id"`
	Name     string        `json:"name"`
	Protocol string        `json:"protocol"`
	WebDAV   Server        `json:"webdav,omitzero"`
	SFTP     SFTPServer    `json:"sftp,omitzero"`
	FTP      FTPServer     `json:"ftp,omitzero"`
	Network  NetworkFolder `json:"network,omitzero"`
}

type Pair struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Local             string   `json:"local"`
	Remote            string   `json:"remote"`
	Transport         string   `json:"transport,omitempty"`
	ConnectionID      string   `json:"connectionId,omitempty"`
	UploadFiles       int      `json:"uploadFiles,omitempty"`
	DownloadFiles     int      `json:"downloadFiles,omitempty"`
	Direction         string   `json:"direction"`
	OneWayMode        string   `json:"oneWayMode"`
	Conflict          string   `json:"conflict"`
	FollowLinks       bool     `json:"followLinks"`
	PreserveHardlinks bool     `json:"preserveHardlinks"`
	MonitorLocal      bool     `json:"monitorLocal,omitempty"`
	AutoSync          bool     `json:"autoSync,omitempty"`
	AutoDeletes       bool     `json:"autoDeletes,omitempty"`
	CheckSeconds      int      `json:"checkSeconds,omitempty"`   // automatic server check interval; 0 uses the default
	Paused            bool     `json:"paused"`                   // skip in Sync all
	Disabled          bool     `json:"disabled,omitempty"`       // never syncs
	Include           []string `json:"include,omitempty"`        // only these files when set (wildcards or re:)
	Ignore            []string `json:"ignore,omitempty"`         // never these files
	SkipSubfolders    bool     `json:"skipSubfolders,omitempty"` // only files directly in the pair folder
	SkipRootFiles     bool     `json:"skipRootFiles,omitempty"`  // off "Include files in the top folder"
	// ExcludeFolders are folders left out of the sync: relative paths with /,
	// no patterns. Missing means none.
	ExcludeFolders []string `json:"excludeFolders,omitempty"`
	SyncTempFiles  bool     `json:"syncTempFiles,omitempty"` // off "Skip temporary files" (*.tmp, *.temp)
	// MoveSource moves the source file to trash after it is transferred and
	// verified; one-way Copy or Upload each version once only.
	MoveSource              bool `json:"moveSource,omitempty"`
	DeleteSourcePermanently bool `json:"deleteSourcePermanently,omitempty"` // instead of moving it to trash
	TrashDays               int  `json:"trashDays,omitempty"`               // empty .fsync-trash run folders older than this; 0 keeps them
	// DeletePermanently deletes files that a sync removes or replaces
	// (mirror and two-way deletions, conflict losers, moved sources) instead
	// of moving them to .fsync-trash.
	DeletePermanently bool `json:"deletePermanently,omitempty"`
}

const MaxTransferFiles = 12
const MaxUploadFiles = MaxTransferFiles

// Limits of a pair's automatic server check interval, in seconds.
const (
	DefaultCheckSeconds = 60
	MinCheckSeconds     = 15
	MaxCheckSeconds     = 3600
)

// ClampCheckSeconds maps a stored interval into the allowed range; 0 is the default.
func ClampCheckSeconds(seconds int) int {
	if seconds == 0 {
		return DefaultCheckSeconds
	}
	return min(MaxCheckSeconds, max(MinCheckSeconds, seconds))
}

// CheckInterval is how long after its last run the pair is checked again.
// Pairs without their own value use fallback.
func (p Pair) CheckInterval(fallback time.Duration) time.Duration {
	if p.CheckSeconds == 0 {
		return fallback
	}
	return time.Duration(ClampCheckSeconds(p.CheckSeconds)) * time.Second
}

func (p Pair) UploadLimit() int   { return min(MaxTransferFiles, max(1, p.UploadFiles)) }
func (p Pair) DownloadLimit() int { return min(MaxTransferFiles, max(1, p.DownloadFiles)) }

// A pair without a number of simultaneous transfers lets FolderSync choose:
// it measures what the connection gains from one more file.
func (p Pair) UploadAuto() bool   { return p.UploadFiles == 0 }
func (p Pair) DownloadAuto() bool { return p.DownloadFiles == 0 }

type Config struct {
	Machine     string       `json:"machine"`
	Server      Server       `json:"server"`
	SFTP        SFTPServer   `json:"sftp,omitzero"`
	Connections []Connection `json:"connections,omitempty"`
	Pairs       []Pair       `json:"pairs"`
	// LogKeepDays is how long archived logs stay: 0 = default (90), -1 = forever.
	LogKeepDays int `json:"logKeepDays,omitempty"`
	// InterfaceFont is the typeface of the windows; empty = DefaultInterfaceFont.
	InterfaceFont string `json:"interfaceFont,omitempty"`
	// Theme is the color theme: empty = light, ThemeDark, ThemeSystem or ThemeSchedule.
	Theme string `json:"theme,omitempty"`
	// ThemeLightFrom and ThemeDarkFrom are the local times, as 15:04, at
	// which ThemeSchedule turns light and dark; empty = 07:00 and 19:00.
	ThemeLightFrom string `json:"themeLightFrom,omitempty"`
	ThemeDarkFrom  string `json:"themeDarkFrom,omitempty"`
}

// Color themes besides the default light one.
const (
	ThemeDark     = "dark"
	ThemeSystem   = "system"   // follow the Windows or browser setting
	ThemeSchedule = "schedule" // light by day, dark by night, on the local clock
)

// Default times of ThemeSchedule.
const (
	DefaultLightFrom = "07:00"
	DefaultDarkFrom  = "19:00"
)

// ThemeTimes returns the schedule's light and dark start times.
func (c Config) ThemeTimes() (lightFrom, darkFrom string) {
	lightFrom, darkFrom = c.ThemeLightFrom, c.ThemeDarkFrom
	if _, ok := ClockMinutes(lightFrom); !ok {
		lightFrom = DefaultLightFrom
	}
	if _, ok := ClockMinutes(darkFrom); !ok {
		darkFrom = DefaultDarkFrom
	}
	return lightFrom, darkFrom
}

// ClockMinutes reads a 15:04 time as minutes after midnight.
func ClockMinutes(clock string) (int, bool) {
	t, err := time.Parse("15:04", clock)
	if err != nil {
		return 0, false
	}
	return t.Hour()*60 + t.Minute(), true
}

// ThemeIsDark reports whether the theme is dark at now. systemDark is the
// operating system's choice, for ThemeSystem.
func (c Config) ThemeIsDark(now time.Time, systemDark bool) bool {
	switch c.Theme {
	case ThemeDark:
		return true
	case ThemeSystem:
		return systemDark
	case ThemeSchedule:
		lightFrom, darkFrom := c.ThemeTimes()
		light, _ := ClockMinutes(lightFrom)
		dark, _ := ClockMinutes(darkFrom)
		minute := now.Hour()*60 + now.Minute()
		switch {
		case light < dark: // light by day, as usual
			return minute < light || minute >= dark
		case dark < light: // dark period inside the day
			return minute >= dark && minute < light
		}
	}
	return false
}

// InterfaceFonts are the typefaces offered for the interface. None is
// bundled or installed: the first seven ship with Windows, and the others
// are offered only where the person already has them.
var InterfaceFonts = []string{
	"Segoe UI", "Segoe UI Variable", "Bahnschrift", "Calibri", "Tahoma", "Verdana", "Arial",
	"Inter", "Noto Sans", "Source Sans 3", "IBM Plex Sans", "Open Sans",
}

const DefaultInterfaceFont = "Segoe UI"

// Protocol returns the stored transport, using WebDAV for older pairs.
func (p Pair) Protocol() string {
	if p.Transport == "" {
		return ProtocolWebDAV
	}
	return p.Transport
}

// KnownProtocol reports whether the engine has a transport for protocol.
func KnownProtocol(protocol string) bool {
	return protocol == ProtocolWebDAV || protocol == ProtocolSFTP || protocol == ProtocolFTP || protocol == ProtocolNetwork
}

// Normalize fills defaults and rejects values the engine does not know.
func (p *Pair) Normalize() error {
	p.Include, p.Ignore = cleanLines(p.Include), cleanLines(p.Ignore)
	if _, err := NewFilter(p.Include, p.Ignore); err != nil {
		return err
	}
	folders, err := normalizeFolders(p.ExcludeFolders)
	if err != nil {
		return err
	}
	p.ExcludeFolders = folders
	if p.SkipSubfolders && p.SkipRootFiles {
		return errors.New("turn on Include subfolders or Include files in the top folder; with both off nothing syncs")
	}
	if !KnownProtocol(p.Protocol()) {
		return errors.New("unknown transfer protocol")
	}
	if p.UploadFiles < 0 || p.UploadFiles > MaxUploadFiles {
		return errors.New("simultaneous uploads must be between 1 and 12")
	}
	if p.DownloadFiles < 0 || p.DownloadFiles > MaxTransferFiles {
		return errors.New("simultaneous downloads must be between 1 and 12")
	}
	if p.Local == "" {
		return errors.New("enter the local folder")
	}
	if p.Remote == "" {
		return errors.New("enter the remote folder; use / for the top folder of the server")
	}
	if !filepath.IsAbs(p.Local) {
		return errors.New("local folder must be an absolute path")
	}
	p.Local = filepath.Clean(p.Local)
	if p.Remote[0] != '/' {
		p.Remote = "/" + p.Remote
	}
	switch p.Direction {
	case DirTwoWay, DirUpload, DirDownload:
	case "":
		p.Direction = DirTwoWay
	default:
		return errors.New("unknown direction " + p.Direction)
	}
	switch p.OneWayMode {
	case ModeCopy, ModeMirror:
	case ModeUploadOnce:
		if p.Direction != DirUpload {
			return errors.New("Upload once requires Upload only")
		}
	case "":
		p.OneWayMode = ModeCopy
	default:
		return errors.New("unknown one-way mode " + p.OneWayMode)
	}
	if p.MoveSource && !p.CanMoveSource() {
		return errors.New("moving the source after transfer works only with Upload only or Download only, in Copy or Upload each version once mode")
	}
	if !p.MoveSource {
		p.DeleteSourcePermanently = false
	}
	p.TrashDays = min(max(p.TrashDays, 0), MaxTrashDays)
	switch p.Conflict {
	case ConflictKeepBoth, ConflictNewest, ConflictLocal, ConflictRemote, ConflictSkip:
	case "":
		p.Conflict = ConflictKeepBoth
	default:
		return errors.New("unknown conflict strategy " + p.Conflict)
	}
	if p.CheckSeconds != 0 {
		p.CheckSeconds = ClampCheckSeconds(p.CheckSeconds)
	}
	if p.Name == "" {
		p.Name = filepath.Base(p.Local)
	}
	if p.ID == "" {
		p.ID = NewID()
	}
	return nil
}

func NewID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// File is a config file guarded by a mutex.
type File struct {
	mu   sync.Mutex
	path string
	cfg  Config
}

func Open(dir string) (*File, error) {
	f := &File{path: filepath.Join(dir, "config.json")}
	b, err := os.ReadFile(f.path)
	if err == nil {
		if err := json.Unmarshal(b, &f.cfg); err != nil {
			return nil, errors.New("config.json is not valid JSON: " + err.Error())
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	for i := range f.cfg.Pairs {
		if f.cfg.Pairs[i].CheckSeconds != 0 {
			f.cfg.Pairs[i].CheckSeconds = ClampCheckSeconds(f.cfg.Pairs[i].CheckSeconds)
		}
	}
	if f.cfg.Machine == "" {
		h, _ := os.Hostname()
		if h == "" {
			h = "machine"
		}
		f.cfg.Machine = h
	}
	return f, nil
}

// Get returns a copy.
func (f *File) Get() Config {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.cfg
	c.Pairs = append([]Pair(nil), f.cfg.Pairs...)
	c.Connections = append([]Connection(nil), f.cfg.Connections...)
	return c
}

// Update applies fn and saves the file.
func (f *File) Update(fn func(*Config) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.cfg
	c.Pairs = append([]Pair(nil), f.cfg.Pairs...)
	c.Connections = append([]Connection(nil), f.cfg.Connections...)
	if err := fn(&c); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	tmp := f.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, f.path); err != nil {
		return err
	}
	f.cfg = c
	return nil
}

// CanMoveSource reports whether the pair's rules allow moving the source
// after a transfer. Two-way and mirror would remove the copy the next run
// compares against, so they never do.
func (p Pair) CanMoveSource() bool {
	return p.Direction != DirTwoWay && p.Direction != "" && p.OneWayMode != ModeMirror
}

// PermanentDelete reports whether a source moved after transfer is deleted
// rather than moved to trash.
func (p Pair) PermanentDelete() bool { return p.DeletePermanently || p.DeleteSourcePermanently }

// MaxTrashDays is the longest trash retention a pair can set.
const MaxTrashDays = 3650

// DefaultTrashDays is offered when a pair starts moving sources to trash.
const DefaultTrashDays = 7
