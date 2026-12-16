package main

import (
	"bytes"
	_ "embed"
	"net/http"
	"strings"
)

// copy of repo root VERSION (go:embed cannot read parent dirs), written by scripts/bump-version
//go:embed VERSION
var versionFile string

// version is the release number from the VERSION file.
var version = strings.TrimSpace(versionFile)

//go:embed index.html
var indexTemplate []byte

// indexHTML is index.html with the version filled in.
var indexHTML = bytes.ReplaceAll(indexTemplate, []byte("__VERSION__"), []byte(version))

//go:embed topology.js
var topologyJS []byte

//go:embed manager.html
var managerTemplate []byte

// managerHTML is manager.html with the version filled in.
var managerHTML = bytes.ReplaceAll(managerTemplate, []byte("__VERSION__"), []byte(version))

//go:embed manager.js
var managerJS []byte

// uiHandler serves index.html at exactly "/", the manager page at /manager (other paths under it return 404).
func uiHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write(indexHTML)
		case "/topology.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			w.Write(topologyJS)
		case "/manager":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write(managerHTML)
		case "/manager.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			w.Write(managerJS)
		default:
			http.NotFound(w, r)
		}
	})
}
