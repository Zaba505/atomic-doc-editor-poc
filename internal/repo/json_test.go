package repo_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

func ptr[T any](v T) *T { return &v }

func TestStatus_json(t *testing.T) {
	t.Parallel()
	const doc = `{
		"schema_version": 1,
		"repository_root": "/work/docs",
		"view": "dev",
		"state": "ready",
		"clean": false,
		"needs_reindex": true,
		"stale_index_count": 2,
		"entries": [
			{"path": "a.md", "status": "modified", "code": "M", "details": null},
			{"path": "b.md", "status": "type_changed", "code": "T", "details": "file -> symlink"}
		]
	}`
	var got repo.Status
	require.NoError(t, json.Unmarshal([]byte(doc), &got))
	require.Equal(t, repo.Status{
		SchemaVersion:   1,
		RepositoryRoot:  "/work/docs",
		View:            "dev",
		State:           "ready",
		Clean:           false,
		NeedsReindex:    true,
		StaleIndexCount: 2,
		Entries: []repo.StatusEntry{
			{Path: "a.md", Status: "modified", Code: "M", Details: nil},
			{Path: "b.md", Status: "type_changed", Code: "T", Details: ptr("file -> symlink")},
		},
	}, got)
}

// TestStatus_json_clean checks the clean tag with its non-zero value, which
// TestStatus_json's dirty document cannot.
func TestStatus_json_clean(t *testing.T) {
	t.Parallel()
	const doc = `{
		"schema_version": 1,
		"repository_root": "/work/docs",
		"view": "main",
		"state": "ready",
		"clean": true,
		"needs_reindex": false,
		"stale_index_count": 0,
		"entries": []
	}`
	var got repo.Status
	require.NoError(t, json.Unmarshal([]byte(doc), &got))
	require.Equal(t, repo.Status{
		SchemaVersion:  1,
		RepositoryRoot: "/work/docs",
		View:           "main",
		State:          "ready",
		Clean:          true,
		Entries:        []repo.StatusEntry{},
	}, got)
}

func TestViewList_json(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		doc  string
		want repo.ViewList
	}{
		{
			name: "nulls",
			doc: `{
				"schema_version": 1,
				"source": "remote",
				"repository_root": null,
				"remote": null,
				"current_view": null,
				"views": [{
					"name": "main",
					"current": false,
					"scope": "shared",
					"parent": null,
					"change_count": 7,
					"own_change_count": null,
					"inherited_change_count": null,
					"state": null,
					"set_id": null
				}]
			}`,
			want: repo.ViewList{
				SchemaVersion: 1,
				Source:        "remote",
				Views: []repo.View{{
					Name:        "main",
					Scope:       "shared",
					ChangeCount: 7,
				}},
			},
		},
		{
			name: "values",
			doc: `{
				"schema_version": 1,
				"source": "local",
				"repository_root": "/work/docs",
				"remote": "origin",
				"current_view": "dev",
				"views": [{
					"name": "dev",
					"current": true,
					"scope": "draft",
					"parent": "main",
					"change_count": 5,
					"own_change_count": 2,
					"inherited_change_count": 3,
					"state": "active",
					"set_id": "set-1"
				}]
			}`,
			want: repo.ViewList{
				SchemaVersion:  1,
				Source:         "local",
				RepositoryRoot: ptr("/work/docs"),
				Remote:         ptr("origin"),
				CurrentView:    ptr("dev"),
				Views: []repo.View{{
					Name:                 "dev",
					Current:              true,
					Scope:                "draft",
					Parent:               ptr("main"),
					ChangeCount:          5,
					OwnChangeCount:       ptr(2),
					InheritedChangeCount: ptr(3),
					State:                ptr("active"),
					SetID:                ptr("set-1"),
				}},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got repo.ViewList
			require.NoError(t, json.Unmarshal([]byte(tc.doc), &got))
			require.Equal(t, tc.want, got)
		})
	}
}

func TestAuthor_json(t *testing.T) {
	t.Parallel()
	var got repo.Author
	require.NoError(t, json.Unmarshal([]byte(`{"name": "Ada", "email": "ada@example.com"}`), &got))
	require.Equal(t, repo.Author{Name: "Ada", Email: "ada@example.com"}, got)
}
