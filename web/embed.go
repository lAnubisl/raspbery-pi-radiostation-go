// Package web contains the embedded templates and static assets for the radio UI.
package web

import "embed"

// Files keeps the web UI available without external files at runtime.
//
//go:embed templates static
var Files embed.FS
