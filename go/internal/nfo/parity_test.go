package nfo

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var parityOut = flag.String("parity-out", "", "optional directory to dump Go NFO outputs for record_golden.py --compare")

type goldenManifest struct {
	GeneratedBy string       `json:"generated_by"`
	Python      string       `json:"python"`
	LXML        any          `json:"lxml"`
	HashSeed    string       `json:"hash_seed"`
	Note        string       `json:"note"`
	Cases       []goldenCase `json:"cases"`
}

type goldenCase struct {
	ID          string     `json:"id"`
	Slug        string     `json:"slug"`
	Source      string     `json:"source"`
	Info        Info       `json:"info"`
	NfoTitle    *string    `json:"nfo_title"`
	OriPlot     *string    `json:"ori_plot"`
	Config      caseConfig `json:"config"`
	ExpectError string     `json:"expect_error"`
	Golden      string     `json:"golden"`
	SHA256      string     `json:"sha256"`
	Bytes       int        `json:"bytes"`
}

type caseConfig struct {
	Summarizer struct {
		NFO struct {
			CustomGenresFields *[]string `json:"custom_genres_fields"`
			CustomTagsFields   *[]string `json:"custom_tags_fields"`
		} `json:"nfo"`
		CensorOptionsRepresentation *[]string `json:"censor_options_representation"`
	} `json:"summarizer"`
}

func optionsForCase(c goldenCase) Options {
	opts := DefaultOptions()
	if c.Config.Summarizer.NFO.CustomGenresFields != nil {
		opts.CustomGenresFields = append([]string{}, (*c.Config.Summarizer.NFO.CustomGenresFields)...)
	}
	if c.Config.Summarizer.NFO.CustomTagsFields != nil {
		opts.CustomTagsFields = append([]string{}, (*c.Config.Summarizer.NFO.CustomTagsFields)...)
	}
	if c.Config.Summarizer.CensorOptionsRepresentation != nil {
		opts.CensorOptions = append([]string{}, (*c.Config.Summarizer.CensorOptionsRepresentation)...)
	}
	return opts
}

func TestParityAgainstPythonGolden(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "golden_manifest.json"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var manifest goldenManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if len(manifest.Cases) < 100 {
		t.Fatalf("manifest has only %d cases", len(manifest.Cases))
	}
	if *parityOut != "" {
		if err := os.MkdirAll(*parityOut, 0o755); err != nil {
			t.Fatalf("create parity out dir: %v", err)
		}
	}

	exact := 0
	orderOnly := 0
	errorCases := 0
	for _, c := range manifest.Cases {
		c := c
		t.Run(c.ID, func(t *testing.T) {
			info := c.Info
			if c.NfoTitle != nil {
				info.NfoTitle = *c.NfoTitle
			} else {
				info.NfoTitle = ""
			}
			if c.OriPlot != nil {
				info.OriPlot = *c.OriPlot
			}
			out, err := Generate(info, optionsForCase(c))
			if c.ExpectError != "" {
				if err == nil {
					t.Fatalf("expected Python %s, got success", c.ExpectError)
				}
				if !strings.Contains(err.Error(), c.ExpectError) {
					t.Fatalf("expected error containing %q, got %v", c.ExpectError, err)
				}
				errorCases++
				return
			}
			if err != nil {
				t.Fatalf("Go Generate failed: %v", err)
			}
			if *parityOut != "" {
				if err := os.WriteFile(filepath.Join(*parityOut, c.Slug+".nfo"), []byte(out), 0o644); err != nil {
					t.Fatalf("dump Go output: %v", err)
				}
			}
			golden, err := os.ReadFile(filepath.Join("testdata", c.Golden))
			if err != nil {
				t.Fatalf("read golden: %v", err)
			}
			sum := sha256.Sum256(golden)
			if c.SHA256 != "" && hex.EncodeToString(sum[:]) != c.SHA256 {
				t.Fatalf("golden sha256 mismatch: manifest %s, file %s", c.SHA256, hex.EncodeToString(sum[:]))
			}
			if len(golden) != c.Bytes {
				t.Fatalf("golden bytes mismatch: manifest %d, file %d", c.Bytes, len(golden))
			}
			if out == string(golden) {
				exact++
				return
			}
			goCanon := canonicalizeNFO([]byte(out))
			pyCanon := canonicalizeNFO(golden)
			if goCanon != nil && pyCanon != nil && bytes.Equal(goCanon, pyCanon) {
				orderOnly++
				return
			}
			pos := firstDiffOffset([]byte(out), golden)
			t.Fatalf("byte diff vs Python golden at offset %d (go %dB, python %dB)",
				pos, len(out), len(golden))
		})
	}
	t.Logf("parity: exact=%d genre_tag_order=%d error=%d total=%d",
		exact, orderOnly, errorCases, len(manifest.Cases))
}

// genreTagBlockRE matches top-level <genre>/<tag> blocks including indentation
// and trailing newline. Escaped text can never contain a literal closing tag,
// and DOTALL allows embedded newlines preserved by lxml in text nodes.
var genreTagBlockRE = regexp.MustCompile(`(?s)  <(genre|tag)>.*?</(?:genre|tag)>\n`)

// canonicalizeNFO sorts contiguous <genre> blocks and contiguous <tag> blocks
// independently. Python's list(set(...)) order depends on string hash
// randomization; Go preserves first-occurrence order, so the only allowed
// non-byte-identical difference is a permutation within those blocks.
func canonicalizeNFO(data []byte) []byte {
	matches := genreTagBlockRE.FindAllIndex(data, -1)
	if len(matches) == 0 {
		return data
	}
	first := matches[0][0]
	last := matches[len(matches)-1][1]
	var joined bytes.Buffer
	blocks := make([]string, 0, len(matches))
	tags := make([]string, 0, len(matches))
	for _, m := range matches {
		block := data[m[0]:m[1]]
		joined.Write(block)
		blocks = append(blocks, string(block))
		if bytes.HasPrefix(block, []byte("  <genre>")) {
			tags = append(tags, "genre")
		} else {
			tags = append(tags, "tag")
		}
	}
	if !bytes.Equal(data[first:last], joined.Bytes()) {
		return nil
	}
	var out bytes.Buffer
	out.Write(data[:first])
	for i := 0; i < len(blocks); {
		j := i + 1
		for j < len(blocks) && tags[j] == tags[i] {
			j++
		}
		group := append([]string{}, blocks[i:j]...)
		sortStrings(group)
		for _, block := range group {
			out.WriteString(block)
		}
		i = j
	}
	out.Write(data[last:])
	return out.Bytes()
}

func sortStrings(items []string) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j] < items[j-1]; j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}

func firstDiffOffset(a, b []byte) int {
	limit := len(a)
	if len(b) < limit {
		limit = len(b)
	}
	for i := 0; i < limit; i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return limit
}
