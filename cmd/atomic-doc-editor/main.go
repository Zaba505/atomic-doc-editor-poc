// Command atomic-doc-editor serves a browser editor for the files of one
// Atomic working copy over HTTPS (docs/design.md), and reaches Atomic through
// the atomicd sidecar on a Unix socket (docs/sidecar.md).
//
// It is the program's edge: it runs internal/app's Init on the OS host that
// app.Acquire returns, with httpserver's defaults and no drain, so Ctrl-C
// stops it at once.
package main

import (
	"github.com/z5labs/humus"
	"github.com/z5labs/humus/http/httpserver"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/app"
)

func main() {
	humus.MainOn(app.Acquire, app.Init, append(httpserver.Defaults(), humus.WithDrain(nil))...)
}
