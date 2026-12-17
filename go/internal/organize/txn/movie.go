package txn

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"javsp-go/internal/organize"
)

var movieFields = []string{"nfo_file", "fanart_file", "poster_file"}

// MovieTransaction mirrors organization.MovieTransaction: it keeps the legacy
// Movie API while staging metadata and tracking live artwork.
type MovieTransaction struct {
	Movie  *organize.Movie
	Tx     *OrganizationTransaction
	Staged bool

	original map[string]string
}

// NewMovieTransaction mirrors MovieTransaction.__init__.
func NewMovieTransaction(movie *organize.Movie, policy string) (*MovieTransaction, error) {
	if movie == nil {
		return nil, valueError("movie is required")
	}
	tx, err := NewOrganizationTransaction(movie.SaveDir, policy)
	if err != nil {
		return nil, err
	}
	return &MovieTransaction{Movie: movie, Tx: tx, original: map[string]string{}}, nil
}

// Enter mirrors MovieTransaction.__enter__: it only enters the underlying
// transaction; StageAssets is a separate explicit step.
func (m *MovieTransaction) Enter() error {
	return m.Tx.Enter()
}

func movieField(movie *organize.Movie, field string) string {
	switch field {
	case "nfo_file":
		return movie.NFOFile
	case "fanart_file":
		return movie.FanartFile
	case "poster_file":
		return movie.PosterFile
	case "save_dir":
		return movie.SaveDir
	default:
		return ""
	}
}

func setMovieField(movie *organize.Movie, field, value string) {
	switch field {
	case "nfo_file":
		movie.NFOFile = value
	case "fanart_file":
		movie.FanartFile = value
	case "poster_file":
		movie.PosterFile = value
	case "save_dir":
		movie.SaveDir = value
	}
}

func relativeTo(base, target string) (string, error) {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return "", valueError("路径不在输出目录内：%s", target)
	}
	if rel == ".." || (len(rel) > 3 && rel[:3] == ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", valueError("路径不在输出目录内：%s", target)
	}
	return rel, nil
}

// StageAssets mirrors MovieTransaction.stage_assets: live images (fanart and
// poster) are redirected into the final output directory, NFO and other assets
// are redirected under <stage>/assets, and movie.save_dir points there so
// relative writes land inside the transaction.
func (m *MovieTransaction) StageAssets() error {
	original := map[string]string{}
	for _, field := range append(append([]string{}, movieFields...), "save_dir") {
		original[field] = movieField(m.Movie, field)
	}
	m.original = original
	saveDir, err := absPath(m.original["save_dir"])
	if err != nil {
		return err
	}
	for _, field := range movieFields {
		path, err := absPath(movieField(m.Movie, field))
		if err != nil {
			return err
		}
		relative, err := relativeTo(saveDir, path)
		if err != nil {
			return err
		}
		if field != "nfo_file" {
			setMovieField(m.Movie, field, filepath.Join(m.Tx.output, relative))
			continue
		}
		staged := filepath.Join(m.Tx.stage, "assets", relative)
		if err := os.MkdirAll(filepath.Dir(staged), 0o777); err != nil {
			return err
		}
		setMovieField(m.Movie, field, staged)
	}
	m.Movie.SaveDir = filepath.Join(m.Tx.stage, "assets")
	m.Staged = true
	return nil
}

// FinalPath mirrors MovieTransaction.final_path: paths inside the staged assets
// directory map back under the resolved output directory.
func (m *MovieTransaction) FinalPath(path string) (string, error) {
	abs, err := absPath(path)
	if err != nil {
		return "", err
	}
	if !m.Staged || m.Tx.stage == "" {
		return abs, nil
	}
	assets := filepath.Join(m.Tx.stage, "assets")
	if !pathInside(assets, abs) {
		return abs, nil
	}
	rel, err := filepath.Rel(assets, abs)
	if err != nil {
		return "", err
	}
	return filepath.Join(m.Tx.output, rel), nil
}

// CollectStagedAssets returns regular files under <stage>/assets in sorted
// order, mirroring sorted((tx.stage/'assets').rglob('*')) filtered by is_file.
func (m *MovieTransaction) CollectStagedAssets() []string {
	if m.Tx.stage == "" {
		return nil
	}
	assets := filepath.Join(m.Tx.stage, "assets")
	if !pathIsDir(assets) {
		return nil
	}
	var files []string
	_ = filepath.WalkDir(assets, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if path == assets {
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		if pathIsRegular(path) {
			files = append(files, path)
		}
		return nil
	})
	return files
}

// Organize mirrors MovieTransaction.organize. The policy argument is accepted
// for signature parity but the underlying transaction policy (set at
// construction) is authoritative, matching the Python implementation.
func (m *MovieTransaction) Organize(useHardlink bool, policy string, move bool) error {
	_ = policy
	finalFields := map[string]string{}
	if m.Staged {
		for _, field := range movieFields {
			final, err := m.FinalPath(movieField(m.Movie, field))
			if err != nil {
				return err
			}
			finalFields[field] = final
		}
	}
	if move {
		paths := m.Movie.OrganizationPaths()
		for i, source := range m.Movie.Files {
			if i >= len(paths) {
				break
			}
			target := paths[i]
			if m.Staged {
				var err error
				target, err = m.FinalPath(target)
				if err != nil {
					return err
				}
			}
			stagedDir := m.Movie.SaveDir
			m.Movie.SaveDir = m.Tx.output
			conflicts, err := m.Movie.OrganizationConflicts(target)
			m.Movie.SaveDir = stagedDir
			if err != nil {
				return err
			}
			if err := m.Tx.AddVideo(source, target, useHardlink, conflicts); err != nil {
				return err
			}
		}
	}
	if m.Staged {
		for _, asset := range m.CollectStagedAssets() {
			final, err := m.FinalPath(asset)
			if err != nil {
				return err
			}
			if err := m.Tx.AddAsset(asset, final); err != nil {
				return err
			}
		}
	}
	if err := m.Tx.Commit(); err != nil {
		return err
	}
	for field, path := range finalFields {
		setMovieField(m.Movie, field, path)
	}
	if m.Staged {
		m.Movie.SaveDir = m.original["save_dir"]
	}
	if move {
		m.Movie.NewPaths = m.Movie.OrganizationPaths()
	}
	return nil
}

// Close mirrors MovieTransaction.__exit__: close the underlying transaction
// and, when assets were staged but the transaction did not commit, restore all
// original movie fields including save_dir.
func (m *MovieTransaction) Close(causes ...error) error {
	err := m.Tx.Close(causes...)
	if m.Staged && !m.Tx.Committed() {
		for field, value := range m.original {
			setMovieField(m.Movie, field, value)
		}
	}
	return err
}

// String makes debugging failed movie transactions clearer.
func (m *MovieTransaction) String() string {
	return fmt.Sprintf("MovieTransaction{staged=%v committed=%v state=%s}", m.Staged, m.Tx.Committed(), m.Tx.State())
}
