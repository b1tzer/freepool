package main

// The management UI is a Vite + React + TypeScript + Tailwind CSS +
// shadcn/ui app (freepool/ui). `npm run build` in freepool/ui emits
// freepool/ui/dist, which is embedded in the binary and served at /
// and /index.html, so https://files.xpro.wang/ opens the UI instead
// of 404ing (FreePool has no other non-/api routes).
// The nginx vhost proxies / to this service; no separate static
// hosting is needed (the nginx container does not mount /srv/freepool).
//
// Build note: the build FAILS if ui/dist is missing — run
// `npm run build` in freepool/ui before `go build` (see
// freepool/ui/README.md). The Dockerfile builds the UI in a node
// stage before the Go stage, so `docker build` needs no local step.

import (
	"embed"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
)

//go:embed all:ui/dist
var uiDist embed.FS

func handleUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/")
	if p == "" || p == "index.html" {
		serveUIFile(w, "index.html", "text/html; charset=utf-8", "no-cache")
		return
	}
	// The brand favicon is a static asset (not a hashed build
	// output), served at /favicon.svg.
	if p == "favicon.svg" {
		serveUIFile(w, "favicon.svg", "image/svg+xml", "public, max-age=86400")
		return
	}
	// Only hashed build assets are served besides the shell; any
	// other path is 404, same as before (no client-side router —
	// navigation is in-app state).
	if !strings.HasPrefix(p, "assets/") {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	clean := path.Clean("/" + p)
	if clean != "/"+p || strings.Contains(clean, "..") {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	ct := mime.TypeByExtension(path.Ext(p))
	if ct == "" {
		ct = "application/octet-stream"
	}
	serveUIFile(w, strings.TrimPrefix(clean, "/"), ct, "public, max-age=31536000, immutable")
}

func serveUIFile(w http.ResponseWriter, name, contentType, cacheControl string) {
	b, err := uiDist.ReadFile("ui/dist/" + name)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.Header().Set("Cache-Control", cacheControl)
	w.WriteHeader(http.StatusOK)
	w.Write(b)
}
