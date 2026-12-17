package main

// The management UI (go/ui/index.html) is embedded in the binary and
// served at / and /index.html, so https://files.xpro.wang/ opens the
// UI instead of 404ing (FreePool has no other non-/api routes).
// The nginx vhost proxies / to this service; no separate static
// hosting is needed (the nginx container does not mount /srv/freepool).

import (
	_ "embed"
	"net/http"
	"strconv"
)

//go:embed ui/index.html
var uiIndexHTML []byte

func handleUI(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/index.html" {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(uiIndexHTML)))
	w.WriteHeader(http.StatusOK)
	w.Write(uiIndexHTML)
}
