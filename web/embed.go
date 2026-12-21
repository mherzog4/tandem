// Package web embeds the guest client assets so the relay ships as a
// single binary (NFR1).
package web

import "embed"

//go:embed index.html app.js lib.js player.html player.js roam.html roam.js session.html session.js terminal.html terminal.js vendor
var Assets embed.FS
