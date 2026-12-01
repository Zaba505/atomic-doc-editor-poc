package atomicrpc

import "github.com/Zaba505/atomic-doc-editor-poc/internal/repo"

// Decode exposes decode to the external tests.
func Decode(op string, err error) *repo.Error { return decode(op, err) }
