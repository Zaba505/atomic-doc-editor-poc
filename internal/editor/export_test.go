package editor

import "github.com/Zaba505/atomic-doc-editor-poc/internal/repo"

// MarkLocalOnly lets the external tests reach the push-state store, which
// later stories drive from CreateView and Push.
func (s *Service) MarkLocalOnly(view string) { s.push.markLocalOnly(view) }

// SetBaselines lets the external tests reach the push-state store.
func (s *Service) SetBaselines(list repo.ViewList, views []string) { s.push.setBaselines(list, views) }
