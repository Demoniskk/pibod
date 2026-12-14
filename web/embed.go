// Package web embeds the built Astro site (web/dist).
package web

import "embed"

//go:embed all:dist
var Dist embed.FS
