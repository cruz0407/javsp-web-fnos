package artwork

import (
	"context"
	"strings"

	"javsp-go/internal/tasks"
)

// canonicalArtworkVersion resolves the version used in artwork/preview URLs.
// Stored artwork revisions produced by the task store take precedence; older
// records/fakes fall back to the record's own artwork_version/updated_at.
func (s *Service) canonicalArtworkVersion(ctx context.Context, filmID string, task map[string]any) string {
	if s.deps.Tasks != nil && strings.TrimSpace(filmID) != "" {
		if value := strings.TrimSpace(s.deps.Tasks.ArtworkVersion(ctx, filmID)); value != "" {
			return value
		}
	}
	if task == nil {
		return ""
	}
	for _, key := range []string{"artwork_version", "updated_at", "finished_at"} {
		if value := strings.TrimSpace(stringOf(task[key])); value != "" {
			return value
		}
	}
	return ""
}

// touchArtworkVersion moves the owning film's artwork revision forward after a
// preview generation, stills generation, image retry or artwork repair. A
// linked auxiliary task resolves to its film record so every view of the same
// artwork invalidates together.
func (s *Service) touchArtworkVersion(ctx context.Context, taskID string, item map[string]any) {
	if s.deps.Tasks == nil {
		return
	}
	target := strings.TrimSpace(taskID)
	if item != nil && tasks.IsAuxiliaryTaskType(stringOf(item["task_type"])) {
		if resolver, ok := s.deps.Tasks.(linkedFilmResolver); ok {
			if resolved, _ := resolver.ResolveLinkedFilm(ctx, item); resolved != nil && resolved.ID != "" {
				target = resolved.ID
			}
		}
	}
	if target != "" {
		_ = s.deps.Tasks.TouchArtworkVersion(ctx, target)
	}
}
