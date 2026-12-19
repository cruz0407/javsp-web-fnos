package tasks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// scanParityPayload assembles every deterministic scan artefact for a fixture:
// discovery order, grouping, review_guard message, plan decisions and the
// normalized forced-scan child tasks. Two checkouts that produce identical
// bytes here return identical responses for the same library.
func scanParityPayload(t *testing.T) ([]byte, map[string]int) {
	t.Helper()
	root := filepath.Join(os.TempDir(), "javsp-198-parity-fixture")
	dataDir := filepath.Join(os.TempDir(), "javsp-198-parity-state")
	fx := buildScanFixture(t, root, dataDir, 110)
	defer fx.Close()
	ctx := context.Background()

	discovered, err := DiscoverVideos(root, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	groups, ambiguous := GroupVideos(discovered)

	guardInspector := scanBenchInspector(fx)
	guardMessage := ""
	if err := guardInspector.GuardGroups(ctx, groups); err != nil {
		guardMessage = err.Error()
	}

	planResult, err := PrepareTasks(ctx, scanPlanOptions(fx))
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]int{}
	for _, decision := range planResult.Decisions {
		states[DecisionState(decision)]++
	}

	normalizeTask := func(task Task) map[string]any {
		normalized := map[string]any{}
		for k, v := range task {
			switch k {
			case "id", "created_at", "batch_id", "config_path":
				continue
			}
			normalized[k] = v
		}
		return normalized
	}
	// Forced scan of the whole library: the ambiguous group vetoes it before any
	// child task is prepared (exact Python parity message).
	forcedOpts := scanPlanOptions(fx)
	forcedOpts.SkipScraped = false
	forcedOpts.PlanOnly = false
	forcedMessage := ""
	if _, forcedErr := PrepareTasks(ctx, forcedOpts); forcedErr != nil {
		forcedMessage = forcedErr.Error()
	} else {
		t.Fatal("forced scan of an ambiguous library must fail")
	}
	// Forced scan of one clean film: normalized scrape child task fields.
	oneOpts := forcedOpts
	oneOpts.InputDirectory = filepath.Join(root, "MVA-000")
	oneResult, err := PrepareTasks(ctx, oneOpts)
	if err != nil {
		t.Fatal(err)
	}
	if len(oneResult.Prepared) != 1 {
		t.Fatalf("prepared=%d", len(oneResult.Prepared))
	}

	payload := map[string]any{
		"discovered":   discovered,
		"groups":       groups,
		"ambiguous":    ambiguous,
		"guard":        guardMessage,
		"decisions":    planResult.Decisions,
		"forced_error": forcedMessage,
		"forced_task":  normalizeTask(oneResult.Prepared[0]),
	}
	encoded, err := DumpJSONPretty(payload)
	if err != nil {
		t.Fatal(err)
	}
	return []byte(encoded), states
}

// TestScanParityDump writes the canonical parity artefact for a checkout so two
// commits can be compared byte for byte:
//
//	JAVSP_SCAN_PARITY_OUT=... go test ./internal/tasks -run TestScanParityDump -count=1
func TestScanParityDump(t *testing.T) {
	outPath := strings.TrimSpace(os.Getenv("JAVSP_SCAN_PARITY_OUT"))
	if outPath == "" {
		t.Skip("set JAVSP_SCAN_PARITY_OUT=<path> to dump the scan parity artefact")
	}
	payload, states := scanParityPayload(t)
	digest := sha256.Sum256(payload)
	if err := os.WriteFile(outPath, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("parity artefact: %s bytes=%d sha256=%s states=%v",
		outPath, len(payload), hex.EncodeToString(digest[:]), states)
}
