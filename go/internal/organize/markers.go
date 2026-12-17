package organize

import (
	"os"
	"path/filepath"

	"javsp-go/internal/artwork"
)

// ManualCoverProtected mirrors organization.manual_cover_protected: a manual
// cover marker is protected against later scrape/repair writes.
func ManualCoverProtected(folder string) bool {
	return markerIsFile(filepath.Join(folder, ManualCoverMarker))
}

// ManualFanartProtected mirrors organization.manual_fanart_protected.
func ManualFanartProtected(folder string) bool {
	return markerIsFile(filepath.Join(folder, ManualFanartMarker))
}

func markerIsFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// validArtwork mirrors artwork_validation.valid_artwork: decodable raster
// image, dimension cap, and not the known DMM placeholder.
func validArtwork(path string) bool {
	if path == "" {
		return false
	}
	return artwork.ValidImage(path)
}

// ManualPosterPreserved mirrors organization.manual_poster_preserved: true
// only when a manual cover marker and a readable poster both exist.
func ManualPosterPreserved(folder, poster string) bool {
	return ManualCoverProtected(folder) && validArtwork(poster)
}

// ManualFanartPreserved mirrors organization.manual_fanart_preserved: true
// only when a manual fanart marker and a readable wide image both exist.
func ManualFanartPreserved(folder, fanart string) bool {
	return ManualFanartProtected(folder) && validArtwork(fanart)
}
