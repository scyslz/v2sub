// Package webui embeds the static subscription dashboard.
package webui

import "embed"

// Files holds the static dashboard assets served at /.
//
//go:embed static
var Files embed.FS
