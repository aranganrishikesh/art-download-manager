// Package adm (Art Download Manager) holds the files embedded into ADM.exe: the app window (ui/) and
// the browser extension (extension/), so the exe can export the extension.
package adm

import "embed"

// UI is the app window (HTML/CSS/JS) served on 127.0.0.1.
//
//go:embed ui
var UI embed.FS

// Extension is the browser extension, exported on request to a folder the
// user can "Load unpacked".
//
//go:embed extension
var Extension embed.FS
