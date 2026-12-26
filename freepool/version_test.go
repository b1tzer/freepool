package main

// GET /api/version: returns the build-time Version variable.

import "testing"

func TestVersionEndpoint(t *testing.T) {
	old := Version
	Version = "v0.14.2-test"
	t.Cleanup(func() { Version = old })
	rec := doRequest(t, handleVersion, "GET", "/api/version", "", nil)
	if rec.Code != 200 {
		t.Fatalf("GET /api/version: %d: %s", rec.Code, rec.Body.String())
	}
	out := decodeJSON(t, rec)
	if out["version"] != "v0.14.2-test" {
		t.Fatalf("version: %+v, want v0.14.2-test", out)
	}
}
