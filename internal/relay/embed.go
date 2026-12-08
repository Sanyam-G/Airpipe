package relay

import (
	"embed"
	"io/fs"
)

// The pages, scripts, styles, icons and fonts are embedded by name, so that
// static/test (the node tests for the scripts) and the record of vendored
// files stay out of the binary.
//
//go:embed static/*.html static/*.js static/*.css static/*.sh static/*.png static/*.ico static/*.svg static/fonts
var staticFiles embed.FS

// StaticFS returns the embedded flow pages and assets rooted at static/.
func StaticFS() fs.FS {
	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic(err)
	}
	return sub
}
