package web

import (
	"net/http"

	"foldersync/internal/config"
	"foldersync/internal/core"
)

// The folder tree and the file name check of the pair form. Each request
// carries the pair as the form shows it, so nothing is saved until Save.

// pairSubfolders lists one level of the source side: the server for
// download-only pairs, this machine otherwise.
func (s *Server) pairSubfolders(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Pair config.Pair `json:"pair"`
		Rel  string      `json:"rel"`
	}
	if err := read(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	var rows []core.Subfolder
	var err error
	if in.Pair.Direction == config.DirDownload {
		rows, err = s.app.ListRemoteSubfolders(r.Context(), in.Pair, in.Rel)
	} else {
		rows, err = core.ListSubfolders(in.Pair, in.Rel)
	}
	if rows == nil {
		rows = []core.Subfolder{}
	}
	reply(w, rows, err)
}

// pairFolderStates works out the loaded rows' states again after a tick or
// a pattern change.
func (s *Server) pairFolderStates(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Pair config.Pair      `json:"pair"`
		Rows []core.Subfolder `json:"rows"`
	}
	if err := read(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	rows, err := core.RowStates(in.Pair, in.Rows)
	reply(w, rows, err)
}

// pairExclude ticks or unticks one folder in an excluded-folders list.
func (s *Server) pairExclude(w http.ResponseWriter, r *http.Request) {
	var in struct {
		List    []string `json:"list"`
		Rel     string   `json:"rel"`
		Exclude bool     `json:"exclude"`
	}
	if err := read(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	var list []string
	var err error
	if in.Exclude {
		list, err = config.ExcludeFolder(in.List, in.Rel)
	} else {
		list, err = config.IncludeFolder(in.List, in.Rel)
	}
	if list == nil {
		list = []string{}
	}
	reply(w, list, err)
}

// pairWhy says whether a file name syncs, and if not, why.
func (s *Server) pairWhy(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Pair config.Pair `json:"pair"`
		Name string      `json:"name"`
	}
	if err := read(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	why, err := core.WhyLeftOut(in.Pair, in.Name)
	reply(w, map[string]string{"reason": why}, err)
}
