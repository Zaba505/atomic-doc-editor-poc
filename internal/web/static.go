package web

import (
	"errors"
	"io/fs"
	"net/http"
	"path"

	"github.com/z5labs/humus/hypermedia"
)

// errNoAsset is a static name that isn't a file of StaticFiles.
var errNoAsset = errors.New("web: no such static file")

// StaticFiles is the embedded static directory: htmx.min.js, app.js and
// app.css.
func StaticFiles() fs.FS {
	sub, err := fs.Sub(files, "static")
	if err != nil {
		// "static" is a valid name, so fs.Sub can't refuse it.
		panic(err)
	}
	return sub
}

// serveStatic serves GET /static/{file...} from fsys, with
// Cache-Control: no-cache. A name that is missing, invalid or a directory is
// a 404 RequestError for the "file" parameter.
func serveStatic(fsys fs.FS) hypermedia.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		name := hypermedia.ParamFrom(r, Asset)
		info, err := fs.Stat(fsys, name)
		if err == nil && info.IsDir() {
			err = errNoAsset
		}
		if err != nil {
			return &hypermedia.RequestError{Status: http.StatusNotFound, Param: "file", Err: err}
		}
		h := w.Header()
		h.Set("Cache-Control", "no-cache")
		// Setting the type here keeps it from the host's MIME tables, which
		// http.ServeFileFS would otherwise consult.
		if ct := contentType(path.Ext(name)); ct != "" {
			h.Set("Content-Type", ct)
		}
		http.ServeFileFS(w, r, fsys, name)
		return nil
	}
}

// contentType is the Content-Type of a static file's extension, or "" to
// let http.ServeFileFS choose.
func contentType(ext string) string {
	switch ext {
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	}
	return ""
}
