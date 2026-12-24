package tasks

import (
	"context"
	"database/sql"
	"strings"
)

// ArtworkVersionSource is one stored record (library_films or tasks row) that
// can contribute a film's canonical artwork version.
type ArtworkVersionSource struct {
	ArtworkVersion string
	UpdatedAt      string
	FinishedAt     string
	Status         string
}

func activeTaskStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "queued", "pending", "running":
		return true
	}
	return false
}

// PickArtworkVersion chooses the canonical artwork cache-busting stamp for a
// film from its stored records. Explicit artwork revisions win over updated_at
// (both move a film's artwork forward), while finished_at is only a fallback
// for legacy rows that carry neither. The latest parseable timestamp wins so
// every view (overview list, film detail, linked auxiliary task) resolves to
// the same value regardless of which row happened to be merged with a newer
// sibling task. A running task's progress-driven updated_at is deliberately
// ignored so the 500ms task poll never changes artwork URLs or resets the
// still strip; once the task reaches a terminal state its updated_at applies
// again and artwork mutations advance the explicit artwork_version field.
func PickArtworkVersionSources(sources ...ArtworkVersionSource) string {
	artworkVersions := make([]string, 0, len(sources))
	updatedAts := make([]string, 0, len(sources))
	finishedAts := make([]string, 0, len(sources))
	for _, source := range sources {
		if strings.TrimSpace(source.ArtworkVersion) != "" {
			artworkVersions = append(artworkVersions, source.ArtworkVersion)
		}
		if activeTaskStatus(source.Status) {
			continue
		}
		updatedAts = append(updatedAts, source.UpdatedAt)
		finishedAts = append(finishedAts, source.FinishedAt)
	}
	primary := make([]string, 0, len(artworkVersions)+len(updatedAts))
	primary = append(primary, artworkVersions...)
	primary = append(primary, updatedAts...)
	if value := latestTimestamp(primary); value != "" {
		return value
	}
	return latestTimestamp(finishedAts)
}

func PickArtworkVersion(artworkVersions, updatedAts, finishedAts []string) string {
	sources := make([]ArtworkVersionSource, 0, len(updatedAts)+len(finishedAts))
	for i := range artworkVersions {
		sources = append(sources, ArtworkVersionSource{ArtworkVersion: artworkVersions[i]})
	}
	for i := range updatedAts {
		sources = append(sources, ArtworkVersionSource{UpdatedAt: updatedAts[i]})
	}
	for i := range finishedAts {
		sources = append(sources, ArtworkVersionSource{FinishedAt: finishedAts[i]})
	}
	return PickArtworkVersionSources(sources...)
}

func latestTimestamp(values []string) string {
	best := ""
	bestTime := 0.0
	bestParsed := false
	for _, raw := range values {
		value := strings.TrimSpace(raw)
		if value == "" {
			continue
		}
		if ts, ok := ParseTimestamp(value); ok {
			if !bestParsed || ts > bestTime {
				best, bestTime, bestParsed = value, ts, true
			}
			continue
		}
		if !bestParsed && best == "" {
			best = value
		}
	}
	return best
}

// ArtworkVersion returns the canonical artwork version for a film id, reading
// the owning library row and task row together (a manual catalog edit may
// update only library_films while a preview/retry revision lands on tasks).
func (s *TaskStore) ArtworkVersion(ctx context.Context, filmID string) string {
	filmID = strings.TrimSpace(filmID)
	if s == nil || filmID == "" {
		return ""
	}
	var sources []ArtworkVersionSource
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		var (
			lfSummaryAV, lfSummaryUpdated, lfSummaryFinished, lfSummaryStatus string
			lfPayloadAV, lfPayloadUpdated, lfPayloadFinished, lfPayloadStatus string
			tSummaryAV, tSummaryUpdated, tSummaryFinished, tSummaryStatus     string
			tPayloadAV, tPayloadUpdated, tPayloadFinished, tPayloadStatus     string
		)
		err := conn.QueryRowContext(ctx, `SELECT
			coalesce(json_extract(lf.summary,'$.artwork_version'),''),
			coalesce(json_extract(lf.summary,'$.updated_at'),''),
			coalesce(json_extract(lf.summary,'$.finished_at'),''),
			coalesce(json_extract(lf.summary,'$.status'),''),
			coalesce(json_extract(lf.payload,'$.artwork_version'),''),
			coalesce(json_extract(lf.payload,'$.updated_at'),''),
			coalesce(json_extract(lf.payload,'$.finished_at'),''),
			coalesce(json_extract(lf.payload,'$.status'),''),
			coalesce(json_extract(t.summary,'$.artwork_version'),''),
			coalesce(json_extract(t.summary,'$.updated_at'),''),
			coalesce(json_extract(t.summary,'$.finished_at'),''),
			coalesce(json_extract(t.summary,'$.status'),''),
			coalesce(json_extract(t.payload,'$.artwork_version'),''),
			coalesce(json_extract(t.payload,'$.updated_at'),''),
			coalesce(json_extract(t.payload,'$.finished_at'),''),
			coalesce(json_extract(t.payload,'$.status'),'')
			FROM (SELECT ? AS id) base
			LEFT JOIN library_films lf ON lf.id = base.id
			LEFT JOIN tasks t ON t.id = base.id`, filmID).Scan(
			&lfSummaryAV, &lfSummaryUpdated, &lfSummaryFinished, &lfSummaryStatus,
			&lfPayloadAV, &lfPayloadUpdated, &lfPayloadFinished, &lfPayloadStatus,
			&tSummaryAV, &tSummaryUpdated, &tSummaryFinished, &tSummaryStatus,
			&tPayloadAV, &tPayloadUpdated, &tPayloadFinished, &tPayloadStatus,
		)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		sources = []ArtworkVersionSource{
			{ArtworkVersion: lfSummaryAV, UpdatedAt: lfSummaryUpdated, FinishedAt: lfSummaryFinished, Status: lfSummaryStatus},
			{ArtworkVersion: lfPayloadAV, UpdatedAt: lfPayloadUpdated, FinishedAt: lfPayloadFinished, Status: lfPayloadStatus},
			{ArtworkVersion: tSummaryAV, UpdatedAt: tSummaryUpdated, FinishedAt: tSummaryFinished, Status: tSummaryStatus},
			{ArtworkVersion: tPayloadAV, UpdatedAt: tPayloadUpdated, FinishedAt: tPayloadFinished, Status: tPayloadStatus},
		}
		return nil
	})
	if err != nil {
		return ""
	}
	return PickArtworkVersionSources(sources...)
}

// TouchArtworkVersion moves a film's artwork revision forward without touching
// updated_at (so library "最近更新" ordering stays independent). It updates the
// owning library row and task row together and bumps the library revision so
// cached overview payloads rebuild with the new artwork version.
func (s *TaskStore) TouchArtworkVersion(ctx context.Context, filmID string) error {
	filmID = strings.TrimSpace(filmID)
	if s == nil || filmID == "" {
		return nil
	}
	stamp := NowISO()
	err := s.withImmediate(ctx, func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, `UPDATE tasks SET
			summary=json_set(summary,'$.artwork_version',?),
			payload=json_set(payload,'$.artwork_version',?)
			WHERE id=?`, stamp, stamp, filmID); err != nil {
			return err
		}
		res, err := conn.ExecContext(ctx, `UPDATE library_films SET
			summary=json_set(summary,'$.artwork_version',?),
			payload=json_set(payload,'$.artwork_version',?)
			WHERE id=?`, stamp, stamp, filmID)
		if err != nil {
			return err
		}
		if changed, _ := res.RowsAffected(); changed > 0 {
			return s.touchLibraryTx(ctx, conn)
		}
		return nil
	})
	if err == nil {
		s.bumpGeneration()
	}
	return err
}
