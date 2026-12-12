// Package assets embeds the dashboard's HTML, JS and CSS into the binary.
package assets

import "embed"

//go:embed index.html login.html app.js style.css logo.svg
var FS embed.FS
