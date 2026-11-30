package repo

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// The reasons an ErrSchema error gives. None of them repeats any part of
// atomic's output, which can hold paths, names and credentials.
const (
	reasonNotJSON      = "output is not valid JSON"
	reasonNotObject    = "output is not a JSON object"
	reasonNotArray     = "output is not a JSON array"
	reasonVersion      = "unsupported document version"
	reasonMissing      = "a required field is missing"
	reasonEmpty        = "a required field is empty"
	reasonTypes        = "a field holds the wrong kind of value"
	reasonNotLocal     = "the list is not the working copy's own"
	reasonLineShape    = "a line has an unexpected shape"
	reasonVersionShape = "the first line is not a version line"
)

// schemaError is an error wrapping [ErrSchema] for op. Its text is only op and
// a fixed reason.
func schemaError(op, reason string) error {
	return fmt.Errorf("%w: %s: %s", ErrSchema, op, reason)
}

// object is a JSON object's members, undecoded.
type object map[string]json.RawMessage

// has reports whether o has every key in nonNull with a value other than
// null, and every key in nullable with any value.
func (o object) has(nonNull, nullable []string) bool {
	for _, k := range nonNull {
		v, ok := o[k]
		if !ok || isNull(v) {
			return false
		}
	}
	for _, k := range nullable {
		if _, ok := o[k]; !ok {
			return false
		}
	}
	return true
}

func isNull(v json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(v), []byte("null"))
}

// version checks the document's schema_version before anything else, so a
// document of another version reports that rather than whichever field it
// changed: it must be present, an integer, and 1.
func (o object) version() string {
	v, ok := o["schema_version"]
	if !ok || isNull(v) {
		return reasonMissing
	}
	var n int
	if err := json.Unmarshal(v, &n); err != nil {
		return reasonTypes
	}
	if n != 1 {
		return reasonVersion
	}
	return ""
}

// decodeObject decodes b as a JSON object. A JSON value that is not an object
// is reasonNotObject.
func decodeObject(b []byte) (object, string) {
	if !json.Valid(b) {
		return nil, reasonNotJSON
	}
	if t := bytes.TrimSpace(b); len(t) == 0 || t[0] != '{' {
		return nil, reasonNotObject
	}
	var o object
	if err := json.Unmarshal(b, &o); err != nil {
		return nil, reasonTypes
	}
	return o, ""
}

// decodeObjects decodes v, which must be a JSON array, as objects, each of
// which must have the given keys. An element that is null or is not an
// object is reasonMissing or reasonTypes.
func decodeObjects(v json.RawMessage, nonNull, nullable []string) string {
	if t := bytes.TrimSpace(v); len(t) == 0 || t[0] != '[' {
		return reasonTypes
	}
	var elems []object
	if err := json.Unmarshal(v, &elems); err != nil {
		return reasonTypes
	}
	for _, e := range elems {
		if !e.has(nonNull, nullable) {
			return reasonMissing
		}
	}
	return ""
}

// decodeStatus decodes `status --json` (design §3.6), checking first that
// schema_version is 1 and then that every field the editor uses is present.
func decodeStatus(op string, b []byte) (Status, error) {
	o, reason := decodeObject(b)
	if reason == "" {
		reason = o.version()
	}
	if reason != "" {
		return Status{}, schemaError(op, reason)
	}
	if !o.has([]string{"schema_version", "repository_root", "view", "clean", "needs_reindex", "entries"}, nil) {
		return Status{}, schemaError(op, reasonMissing)
	}
	if reason := decodeObjects(o["entries"], []string{"path", "status", "code"}, nil); reason != "" {
		return Status{}, schemaError(op, reason)
	}
	var s Status
	if err := json.Unmarshal(b, &s); err != nil {
		return Status{}, schemaError(op, reasonTypes)
	}
	return s, nil
}

// decodeViewList decodes `view list [--remote=<name>] --json` (design §3.6),
// checking first that schema_version is 1 and then that every field the
// editor uses is present. It does not check source.
func decodeViewList(op string, b []byte) (ViewList, error) {
	o, reason := decodeObject(b)
	if reason == "" {
		reason = o.version()
	}
	if reason != "" {
		return ViewList{}, schemaError(op, reason)
	}
	if !o.has([]string{"schema_version", "source", "views"}, []string{"current_view"}) {
		return ViewList{}, schemaError(op, reasonMissing)
	}
	if reason := decodeObjects(o["views"], []string{"name", "current", "scope", "change_count"}, []string{"parent", "state"}); reason != "" {
		return ViewList{}, schemaError(op, reason)
	}
	var l ViewList
	if err := json.Unmarshal(b, &l); err != nil {
		return ViewList{}, schemaError(op, reasonTypes)
	}
	return l, nil
}

// decodeLog decodes `log --format=json`: a JSON array whose every element has
// a non-empty hash.
func decodeLog(op string, b []byte) ([]LogEntry, error) {
	if !json.Valid(b) {
		return nil, schemaError(op, reasonNotJSON)
	}
	if t := bytes.TrimSpace(b); len(t) == 0 || t[0] != '[' {
		return nil, schemaError(op, reasonNotArray)
	}
	var entries []LogEntry
	if err := json.Unmarshal(b, &entries); err != nil {
		return nil, schemaError(op, reasonTypes)
	}
	for _, e := range entries {
		if e.Hash == "" {
			return nil, schemaError(op, reasonEmpty)
		}
	}
	return entries, nil
}

// decodeIdentity decodes an identity document, whose name and id must be
// present and non-empty.
func decodeIdentity(op string, b []byte) (IdentityDoc, error) {
	o, reason := decodeObject(b)
	if reason != "" {
		return IdentityDoc{}, schemaError(op, reason)
	}
	if !o.has([]string{"name", "id"}, nil) {
		return IdentityDoc{}, schemaError(op, reasonMissing)
	}
	var d IdentityDoc
	if err := json.Unmarshal(b, &d); err != nil {
		return IdentityDoc{}, schemaError(op, reasonTypes)
	}
	if d.Name == "" || d.ID == "" {
		return IdentityDoc{}, schemaError(op, reasonEmpty)
	}
	return d, nil
}

// decodeChange decodes a change document, whose hash must be present.
func decodeChange(op string, b []byte) (ChangeDoc, error) {
	o, reason := decodeObject(b)
	if reason != "" {
		return ChangeDoc{}, schemaError(op, reason)
	}
	if !o.has([]string{"hash"}, nil) {
		return ChangeDoc{}, schemaError(op, reasonMissing)
	}
	var d ChangeDoc
	if err := json.Unmarshal(b, &d); err != nil {
		return ChangeDoc{}, schemaError(op, reasonTypes)
	}
	return d, nil
}
