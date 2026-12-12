// Package web serves the browser GUI. It is a thin layer over core.App, so a
// native window can replace it later without touching the engine.
package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

//go:embed static
var static embed.FS

type Server struct {
	app   *core.App
	token string
	addr  string
	srv   *http.Server
}

// Start serves the interface on a private loopback port for this session.
func Start(app *core.App) (*Server, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	token := make([]byte, 24)
	rand.Read(token)
	s := &Server{app: app, token: hex.EncodeToString(token), addr: ln.Addr().String()}
	mux := http.NewServeMux()
	sub, _ := fs.Sub(static, "static")
	mux.Handle("/", http.FileServer(http.FS(sub)))
	mux.HandleFunc("GET /api/state", s.state)
	mux.HandleFunc("GET /api/connection", s.connection)
	mux.HandleFunc("GET /api/log", s.log)
	mux.HandleFunc("GET /api/browse/local", s.browseLocal)
	mux.HandleFunc("GET /api/browse/remote", s.browseRemote)
	mux.HandleFunc("POST /api/browse/remote/mkdir", s.remoteMkdir)
	mux.HandleFunc("POST /api/server/test", s.serverTest)
	mux.HandleFunc("POST /api/server", s.serverSave)
	mux.HandleFunc("POST /api/sftp/test", s.sftpTest)
	mux.HandleFunc("POST /api/sftp", s.sftpSave)
	mux.HandleFunc("POST /api/network/test", s.networkTest)
	mux.HandleFunc("POST /api/network", s.networkSave)
	mux.HandleFunc("POST /api/pairs", s.pairSave)
	mux.HandleFunc("POST /api/pairs/preview-change", s.pairPreview)
	mux.HandleFunc("POST /api/pairs/subfolders", s.pairSubfolders)
	mux.HandleFunc("POST /api/pairs/folder-states", s.pairFolderStates)
	mux.HandleFunc("POST /api/pairs/exclude", s.pairExclude)
	mux.HandleFunc("POST /api/pairs/why", s.pairWhy)
	mux.HandleFunc("GET /api/logs", s.logInfo)
	mux.HandleFunc("POST /api/logs/keep", s.logKeep)
	mux.HandleFunc("GET /api/appearance", s.appearance)
	mux.HandleFunc("POST /api/appearance", s.appearanceSave)
	mux.HandleFunc("GET /logfile", s.logFile)
	mux.HandleFunc("POST /api/pairs/delete", s.pairDelete)
	mux.HandleFunc("POST /api/pairs/sync", s.pairSync)
	mux.HandleFunc("POST /api/pairs/retry", s.pairRetry)
	mux.HandleFunc("POST /api/pairs/pause", s.pairPause)
	mux.HandleFunc("POST /api/pairs/disable", s.pairDisable)
	mux.HandleFunc("POST /api/pairs/sync-all", s.syncAll)
	s.srv = &http.Server{Handler: s.guard(mux), ReadHeaderTimeout: 10 * time.Second}
	go s.srv.Serve(ln)
	return s, nil
}

func (s *Server) URL() string { return "http://" + s.addr + "/?token=" + s.token }

func (s *Server) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s.srv.Shutdown(ctx)
}

func (s *Server) tokenOK(t string) bool {
	return subtle.ConstantTimeCompare([]byte(t), []byte(s.token)) == 1
}

// guard keeps other web pages and other users of the machine out.
func (s *Server) guard(next http.Handler) http.Handler {
	_, port, _ := net.SplitHostPort(s.addr)
	cookieName := "fs_token_" + port
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != s.addr {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		if t := r.URL.Query().Get("token"); t != "" && r.URL.Path == "/" && s.tokenOK(t) {
			http.SetCookie(w, &http.Cookie{Name: cookieName, Value: t, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		c, err := r.Cookie(cookieName)
		if err != nil || !s.tokenOK(c.Value) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`<body style="font-family:sans-serif;margin:3em"><h2>FolderSync</h2><p>Open this page from the FolderSync tray icon.</p></body>`))
			return
		}
		if r.Method != http.MethodGet && r.Header.Get("X-FolderSync") != "1" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'")
		w.Header().Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	if v == nil {
		v = map[string]bool{"ok": true}
	}
	json.NewEncoder(w).Encode(v)
}

func read(r *http.Request, v any) error {
	return json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(v)
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	reply(w, s.app.Snapshot(), nil)
}

func (s *Server) log(w http.ResponseWriter, r *http.Request) {
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	reply(w, s.app.Logs(after), nil)
}

func (s *Server) browseLocal(w http.ResponseWriter, r *http.Request) {
	l, err := s.app.BrowseLocal(r.URL.Query().Get("path"))
	reply(w, l, err)
}

func (s *Server) browseRemote(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	protocol := (config.Pair{Transport: q.Get("transport")}).Protocol()
	l, err := s.app.BrowseRemoteConnection(r.Context(), q.Get("path"), protocol, q.Get("connectionId"))
	reply(w, l, err)
}

func (s *Server) connection(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	id := query.Get("id")
	if query.Get("transport") == config.ProtocolSFTP {
		settings, err := s.app.SFTPSettingsFor(id)
		reply(w, settings, err)
		return
	}
	if query.Get("transport") == config.ProtocolNetwork {
		settings, err := s.app.NetworkSettingsFor(id)
		reply(w, settings, err)
		return
	}
	settings, err := s.app.WebDAVSettings(id)
	reply(w, settings, err)
}

func (s *Server) serverTest(w http.ResponseWriter, r *http.Request) {
	var in core.ServerInput
	if err := read(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	reply(w, s.app.TestServer(r.Context(), in), nil)
}

func (s *Server) serverSave(w http.ResponseWriter, r *http.Request) {
	var in core.ServerInput
	if err := read(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	id, err := s.app.SaveWebDAV(in)
	reply(w, map[string]string{"connectionId": id}, err)
}

func (s *Server) sftpTest(w http.ResponseWriter, r *http.Request) {
	var input core.SFTPInput
	if err := read(r, &input); err != nil {
		reply(w, nil, err)
		return
	}
	reply(w, s.app.TestSFTP(r.Context(), input), nil)
}

func (s *Server) sftpSave(w http.ResponseWriter, r *http.Request) {
	var input core.SFTPInput
	if err := read(r, &input); err != nil {
		reply(w, nil, err)
		return
	}
	id, err := s.app.SaveSFTPConnection(r.Context(), input)
	reply(w, map[string]string{"connectionId": id}, err)
}

func (s *Server) networkTest(w http.ResponseWriter, r *http.Request) {
	var input core.NetworkInput
	if err := read(r, &input); err != nil {
		reply(w, nil, err)
		return
	}
	reply(w, s.app.TestNetwork(r.Context(), input), nil)
}

func (s *Server) networkSave(w http.ResponseWriter, r *http.Request) {
	var input core.NetworkInput
	if err := read(r, &input); err != nil {
		reply(w, nil, err)
		return
	}
	id, err := s.app.SaveNetwork(r.Context(), input)
	reply(w, map[string]string{"connectionId": id}, err)
}

// pairSave stores a pair. When the edit changes a folder location the page
// first asks the person and sends the answer as onPathChange: "move" or "rescan".
func (s *Server) pairSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		config.Pair
		OnPathChange string `json:"onPathChange"`
		CreateLocal  bool   `json:"createLocal"` // the person agreed to create a missing local folder
	}
	if err := read(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	if in.CreateLocal {
		if p := in.Pair; p.Normalize() == nil {
			if _, err := os.Stat(p.Local); errors.Is(err, fs.ErrNotExist) {
				if err := core.CreateLocalFolder(p.Local); err != nil {
					reply(w, nil, err)
					return
				}
			}
		}
	}
	// A move of a large folder to another drive takes longer than a page
	// request should; it keeps running when the browser gives up.
	p, err := s.app.SavePairWith(context.WithoutCancel(r.Context()), in.Pair, in.OnPathChange)
	var missing *core.LocalMissingError
	if errors.As(err, &missing) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error(), "missingLocal": missing.Path})
		return
	}
	reply(w, p, err)
}

func (s *Server) pairPreview(w http.ResponseWriter, r *http.Request) {
	var p config.Pair
	if err := read(r, &p); err != nil {
		reply(w, nil, err)
		return
	}
	pv, err := s.app.PreviewChange(r.Context(), p)
	reply(w, pv, err)
}

func (s *Server) logInfo(w http.ResponseWriter, r *http.Request) { reply(w, s.app.LogInfo(), nil) }

func (s *Server) logKeep(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Days int `json:"days"`
	}
	if err := read(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	reply(w, nil, s.app.SetLogKeep(in.Days))
}

// appearance reports the interface font and the choices. The browser falls
// back to system-ui for a font it lacks.
func (s *Server) appearance(w http.ResponseWriter, r *http.Request) {
	cfg := s.app.Config()
	font := cfg.InterfaceFont
	if font == "" {
		font = config.DefaultInterfaceFont
	}
	lightFrom, darkFrom := cfg.ThemeTimes()
	reply(w, map[string]any{"font": font, "fonts": config.InterfaceFonts, "theme": cfg.Theme,
		"lightFrom": lightFrom, "darkFrom": darkFrom}, nil)
}

func (s *Server) appearanceSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Font      string `json:"font"`
		Theme     string `json:"theme"`
		LightFrom string `json:"lightFrom"`
		DarkFrom  string `json:"darkFrom"`
	}
	if err := read(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	if err := s.app.SetTheme(in.Theme); err != nil {
		reply(w, nil, err)
		return
	}
	if in.LightFrom != "" || in.DarkFrom != "" {
		if err := s.app.SetThemeTimes(in.LightFrom, in.DarkFrom); err != nil {
			reply(w, nil, err)
			return
		}
	}
	reply(w, nil, s.app.SetInterfaceFont(in.Font))
}

// logFile shows or downloads the full log of one day as plain text.
func (s *Server) logFile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	day := q.Get("day")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if q.Get("download") == "1" {
		name := "foldersync-" + day + ".log"
		if day == "" {
			name = "foldersync-" + time.Now().Format("2006-01-02") + ".log"
		}
		w.Header().Set("Content-Disposition", `attachment; filename="`+strings.Map(func(c rune) rune {
			if c == '"' || c < 32 {
				return '-'
			}
			return c
		}, name)+`"`)
	}
	if err := s.app.WriteLog(w, day, q.Get("pair"), q.Get("problems") == "1"); err != nil {
		w.Write([]byte(err.Error() + "\n"))
	}
}

type pairReq struct {
	ID           string `json:"id"`
	AllowDeletes bool   `json:"allowDeletes"`
	Paused       bool   `json:"paused"`
	Disabled     bool   `json:"disabled"`
}

func (s *Server) pairDelete(w http.ResponseWriter, r *http.Request) {
	var in pairReq
	if err := read(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	reply(w, nil, s.app.DeletePair(in.ID))
}

func (s *Server) pairSync(w http.ResponseWriter, r *http.Request) {
	var in pairReq
	if err := read(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	reply(w, nil, s.app.SyncNow(in.ID, in.AllowDeletes))
}

func (s *Server) pairRetry(w http.ResponseWriter, r *http.Request) {
	var in pairReq
	if err := read(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	reply(w, nil, s.app.RetryNow(in.ID))
}

func (s *Server) pairPause(w http.ResponseWriter, r *http.Request) {
	var in pairReq
	if err := read(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	reply(w, nil, s.app.SetPaused(in.ID, in.Paused))
}

func (s *Server) syncAll(w http.ResponseWriter, r *http.Request) {
	s.app.SyncAll()
	reply(w, nil, nil)
}

func (s *Server) remoteMkdir(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path, Name, Transport, ConnectionID string
		Existing                            []string
	}
	if err := read(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	protocol := (config.Pair{Transport: in.Transport}).Protocol()
	created, err := s.app.CreateRemoteFolder(r.Context(), in.Path, in.Name, protocol, in.ConnectionID, in.Existing)
	reply(w, map[string]string{"path": created}, err)
}

func (s *Server) pairDisable(w http.ResponseWriter, r *http.Request) {
	var in pairReq
	if err := read(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	reply(w, nil, s.app.SetDisabled(in.ID, in.Disabled))
}
