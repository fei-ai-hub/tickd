package web

import "embed"

// FS contains the embedded Web UI assets.
//
//go:embed index.html app.js style.css favicon.svg
var FS embed.FS
