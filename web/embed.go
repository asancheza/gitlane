package web

import "embed"

//go:embed *.html *.css *.js *.svg
var Assets embed.FS
