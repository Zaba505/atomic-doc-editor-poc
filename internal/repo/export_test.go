package repo

import "github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"

// ParseStderr exposes parseStderr to the external tests.
func ParseStderr(stderr []byte, exit int) (message string, stages []string, hint string) {
	return parseStderr(stderr, exit)
}

// Classify exposes classify to the external tests.
func Classify(op string, res atomiccli.Result, runErr error) *Error {
	return classify(op, res, runErr)
}

// *atomiccli.Client is the Runner the program wires in.
var _ Runner = (*atomiccli.Client)(nil)
