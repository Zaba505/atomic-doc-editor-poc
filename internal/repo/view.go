package repo

import (
	"fmt"
	"regexp"
	"strings"
)

// newViewName is the allowlist for a view the editor creates (design §8.2). It
// is a strict subset of both atomic's local rules and its service rules.
var newViewName = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]{0,98}[A-Za-z0-9_-])?$`)

// ValidNewViewName reports whether name may be used for a new view: 1 to 100
// ASCII letters, digits, '.', '_' or '-', starting with a letter or digit, not
// ending with '.', and not containing "..". Otherwise the error wraps
// [ErrInvalidViewName].
//
// The error never repeats name, which comes from the browser.
func ValidNewViewName(name string) error {
	if !newViewName.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("%w: want 1 to 100 of A-Z, a-z, 0-9, '.', '_' and '-', starting with a letter or digit, not ending with '.', and without \"..\"", ErrInvalidViewName)
	}
	return nil
}
