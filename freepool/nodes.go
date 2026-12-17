package main

// Local-disk node status, served to the UI as GET /api/nodes.
//
// Since Garage was retired (2026-12-17), the three Oracle nodes each
// run a pool-agent that stores whole files under /srv/pool. FreePool
// queries each agent's unauthenticated GET /health server-side (the
// agent's /health exposes no credentials) and returns the same JSON
// shape the UI already expects, so the frontend needs no change.
// A node that does not answer is reported is_up=false with the
// capacity from backends.json instead of disappearing.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var agentHTTP = &http.Client{Timeout: 5 * time.Second}

// agentHealth mirrors GET /health on pool-agent.
type agentHealth struct {
	OK               bool   `json:"ok"`
	Hostname         string `json:"hostname"`
	Bucket           string `json:"bucket"`
	CapacityBytes    int64  `json:"capacity_bytes"`
	UsedBytes        int64  `json:"used_bytes"`
	DiskTotalBytes   int64  `json:"disk_total_bytes"`
	DiskAvailBytes   int64  `json:"disk_available_bytes"`
	Version          string `json:"version"`
}

// DiskNode is the UI-facing shape: one row per local-disk node.
// JSON field names are unchanged from the Garage era so the frontend
// (ui/index.html, tab "接入设备") keeps working.
type DiskNode struct {
	ID                 string `json:"id"`
	Hostname           string `json:"hostname"`
	Addr               string `json:"addr"`
	IsUp               bool   `json:"is_up"`
	Version            string `json:"version"`
	Zone               string `json:"zone"`
	CapacityBytes      int64  `json:"capacity_bytes"`
	DataAvailableBytes int64  `json:"data_available_bytes"`
	DataTotalBytes     int64  `json:"data_total_bytes"`
	LastSeenSecsAgo    *int64 `json:"last_seen_secs_ago,omitempty"`
}

// diskBackends returns the configured local-disk backends in
// backends.json order (rowid preserves the insert order).
func diskBackends() ([]Backend, error) {
	rows, err := db.Query(
		"SELECT name, endpoint, bucket, region, capacity_bytes FROM backends "+
			"WHERE name LIKE '%-disk' ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Backend
	for rows.Next() {
		var b Backend
		if err := rows.Scan(&b.Name, &b.Endpoint, &b.Bucket, &b.Region, &b.CapacityBytes); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func fetchDiskNodes() ([]DiskNode, error) {
	backends, err := diskBackends()
	if err != nil {
		return nil, err
	}
	nodes := make([]DiskNode, 0, len(backends))
	for _, b := range backends {
		host := b.Endpoint
		if u, err := url.Parse(b.Endpoint); err == nil && u.Host != "" {
			host = u.Host
		} else {
			host = strings.TrimPrefix(strings.TrimPrefix(b.Endpoint, "http://"), "https://")
		}
		node := DiskNode{
			ID: b.Name, Hostname: strings.TrimSuffix(b.Name, "-disk"),
			Addr: host, IsUp: false, Zone: "ashburn",
			CapacityBytes: b.CapacityBytes,
		}
		resp, err := agentHTTP.Get(strings.TrimRight(b.Endpoint, "/") + "/health")
		if err != nil {
			nodes = append(nodes, node)
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			nodes = append(nodes, node)
			continue
		}
		var h agentHealth
		if err := json.Unmarshal(body, &h); err != nil || !h.OK {
			nodes = append(nodes, node)
			continue
		}
		node.IsUp = true
		node.Hostname = h.Hostname
		node.Version = h.Version
		node.CapacityBytes = h.CapacityBytes
		node.DataAvailableBytes = h.DiskAvailBytes
		node.DataTotalBytes = h.DiskTotalBytes
		nodes = append(nodes, node)
	}
	return nodes, nil
}

func handleNodes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !requireAuth(w, r) {
		return
	}
	nodes, err := fetchDiskNodes()
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if nodes == nil {
		nodes = []DiskNode{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"nodes": nodes})
}
