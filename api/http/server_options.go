package http

import "time"

// HTTP server hardening shared by the endless (Unix), net/http (Windows) and
// ACME listeners.
//
// ReadHeaderTimeout bounds a slow header send (Slowloris) without limiting
// request bodies. No ReadTimeout or WriteTimeout is set: both would kill
// legitimate large uploads and long-running build/download responses.
// IdleTimeout covers keep-alive gaps between client heartbeats (~40s) and
// admin polling while still closing forgotten sockets. MaxHeaderBytes matches
// net/http's 1 MiB default but is stated explicitly.
const (
	ReadHeaderTimeout = 10 * time.Second
	IdleTimeout       = 120 * time.Second
	MaxHeaderBytes    = 1 << 20
)
