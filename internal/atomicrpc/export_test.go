package atomicrpc

import (
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/setup"
)

// Decode exposes decode to the external tests.
func Decode(op string, err error) *repo.Error { return decode(op, err) }

// DecodeSetup exposes decodeSetup to the external tests.
func DecodeSetup(op string, err error) *setup.Error { return decodeSetup(op, err) }
