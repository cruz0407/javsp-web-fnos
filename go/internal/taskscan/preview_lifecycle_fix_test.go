package taskscan

import (
	"context"
	"encoding/json"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"javsp-go/internal/artwork"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

func failingProbePreviewFFmpeg() *artwork.FFmpeg {
	runner := artwork.CommandRunner(func(ctx context.Context, name string, args []string, timeout float64) (artwork.CommandResult, error) {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "-show_entries") {
			return artwork.CommandResult{ExitCode: 1, Stderr: []byte("Invalid data found when processing input\n")}, nil
		}
		if strings.Contains(joined, "-hwaccels") {
			return artwork.CommandResult{ExitCode: 0, Stdout: []byte("Hardware acceleration methods:\nnone\n")}, nil
		}
		if strings.Contains(joined, "-version") {
			return artwork.CommandResult{ExitCode: 0, Stdout: []byte("ffmpeg version 6.1\n")}, nil
		}
		return artwork.CommandResult{ExitCode: 1, Stderr: []byte("unexpected command\n")}, nil
	})
	ff := artwork.NewFFmpeg(artwork.FFmpegDeps{
		Env:      func(string) string { return "" },
		LookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
		Run:      runner,
		Glob:     func(string) []string { return nil },
		Access:   func(string) bool { return false },
		Platform: "linux", OSName: "linux",
	})
	none := "none"
	_ = ff.SetMode(&none)
	return ff
}

func blockingPreviewFFmpeg(t *testing.T) (*artwork.FFmpeg, <-chan struct{}, <-chan struct{}) {
	t.Helper()
	started := make(chan struct{})
	finished := make(chan struct{})
	var startOnce, finishOnce sync.Once
	runner := artwork.CommandRunner(func(ctx context.Context, name string, args []string, timeout float64) (artwork.CommandResult, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "-show_entries"):
			meta := `{"format":{"filename":"/movies/ABC-123.mp4","size":"1048576","duration":"60.0"},` +
				`"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080,"r_frame_rate":"30000/1001","duration":"60.0"},` +
				`{"codec_type":"audio","codec_name":"aac"}]}`
			return artwork.CommandResult{ExitCode: 0, Stdout: []byte(meta)}, nil
		case strings.Contains(joined, "-hwaccels"):
			return artwork.CommandResult{ExitCode: 0, Stdout: []byte("Hardware acceleration methods:\nnone\n")}, nil
		case strings.Contains(joined, "-version"):
			return artwork.CommandResult{ExitCode: 0, Stdout: []byte("ffmpeg version 6.1\n")}, nil
		case strings.Contains(joined, "-init_hw_device"):
			return artwork.CommandResult{ExitCode: 1}, nil
		}
		startOnce.Do(func() { close(started) })
		<-ctx.Done()
		finishOnce.Do(func() { close(finished) })
		return artwork.CommandResult{ExitCode: -1}, ctx.Err()
	})
	ff := artwork.NewFFmpeg(artwork.FFmpegDeps{
		Env:      func(string) string { return "" },
		LookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
		Run:      runner,
		Glob:     func(string) []string { return nil },
		Access:   func(string) bool { return false },
		Platform: "linux", OSName: "linux",
	})
	none := "none"
	_ = ff.SetMode(&none)
	return ff, started, finished
}

func seedLinkedFilmRecord(t *testing.T, env *testEnv, filmID, video, folder string) {
	t.Helper()
	ctx := context.Background()
	if _, err := env.store.CatalogDiscoveryMany(ctx, []map[string]any{{
		"id": filmID, "task_type": "scrape", "status": "succeeded",
		"input_directory": video, "input_files": []any{video},
		"title": "Title",
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "ABC-123", "title": "Title"},
			"output":   map[string]any{"save_dir": folder},
		},
	}}); err != nil {
		t.Fatal(err)
	}
}

// previewStateForTask scans data/preview-cache/state for the record whose
// task_id matches (verifying H-1 identity writes and H-2 failure state).
func previewStateForTask(t *testing.T, dataDir, taskID string) map[string]any {
	t.Helper()
	root := filepath.Join(dataDir, "preview-cache", "state")
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, entry.Name()))
		if err != nil {
			continue
		}
		var payload map[string]any
		if json.Unmarshal(raw, &payload) != nil {
			continue
		}
		if text, _ := payload["task_id"].(string); text == taskID {
			return payload
		}
	}
	return nil
}

func addSharedSiblingVideo(t *testing.T, folder string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(folder, "ZZZ-999.mp4"), []byte("sibling-video"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestAuxiliaryPreviewSharedDirectoryUsesLinkedFilmIdentity covers H-1 for the
// copy / actor_backfill / artwork_repair internal preview steps in a shared
// directory (cache target): state, cache target and fingerprint are written
// under the linked film id, so the film detail/preview fields resolve to done
// with non-zero frames.
func TestAuxiliaryPreviewSharedDirectoryUsesLinkedFilmIdentity(t *testing.T) {
	t.Run("copy", func(t *testing.T) {
		env := newTestEnvWith(t, func(d *Deps) {
			d.Artwork = artwork.New(artwork.Deps{DataDir: d.DataDir, Tasks: d.Tasks, FFmpeg: fakePreviewFFmpeg()})
		})
		movie := seedMovie(t, env, testDefaultNFO)
		addSharedSiblingVideo(t, movie.folder)
		const filmID = "film-shared-copy"
		seedLinkedFilmRecord(t, env, filmID, movie.video, movie.folder)
		runner, _ := copySidecarStub(t, map[string]any{
			"ok": true, "attempts": []any{}, "source": "dmm", "source_url": "",
			"source_version": map[string]any{}, "plot": "あらすじ",
			"translated_plot": "", "translation_error": "", "translation_engine": "",
		})
		env.svc.copySidecar = runner
		task := copyTask("copy-h1", movie, "ABC-123", map[string]any{"preview_gap": true, "library_id": filmID})
		id := env.seedTask(task)
		record := env.runHandlerTask(id)
		if record.String("status") != tasks.TaskSucceeded || record.String("error") != "" {
			t.Fatalf("copy status=%s error=%q logs=%v", record.String("status"), record.String("error"), record.Strings("log_tail"))
		}
		assertFilmPreviewDone(t, env, filmID, "copy-h1", movie.folder)
	})

	t.Run("actor_backfill", func(t *testing.T) {
		env := newTestEnvWith(t, func(d *Deps) {
			d.Artwork = artwork.New(artwork.Deps{DataDir: d.DataDir, Tasks: d.Tasks, FFmpeg: fakePreviewFFmpeg()})
		})
		movie := seedMovie(t, env, actorGapNFO)
		addSharedSiblingVideo(t, movie.folder)
		const filmID = "film-shared-actor"
		seedLinkedFilmRecord(t, env, filmID, movie.video, movie.folder)
		runner, _ := actorSidecarStub(t, actorFilledPayload("javdbfix", "演员甲", "演员乙"))
		env.svc.actorSidecar = runner
		task := actorBackfillTask("actor-h1", movie, "ABC-123", map[string]any{"preview_gap": true, "library_id": filmID})
		id := env.seedTask(task)
		record := env.runHandlerTask(id)
		if record.String("status") != tasks.TaskSucceeded || record.String("error") != "" {
			t.Fatalf("actor status=%s error=%q logs=%v", record.String("status"), record.String("error"), record.Strings("log_tail"))
		}
		assertFilmPreviewDone(t, env, filmID, "actor-h1", movie.folder)
	})

	t.Run("artwork_repair", func(t *testing.T) {
		env := newTestEnvWith(t, func(d *Deps) {
			d.Artwork = artwork.New(artwork.Deps{DataDir: d.DataDir, Tasks: d.Tasks, FFmpeg: fakePreviewFFmpeg()})
		})
		movie := seedMovie(t, env, testPlotNFO)
		_ = os.Remove(movie.nfo)
		movie.nfo = filepath.Join(movie.folder, "ABC-123.nfo")
		if err := os.WriteFile(movie.nfo, []byte(testPlotNFO), 0o644); err != nil {
			t.Fatal(err)
		}
		addSharedSiblingVideo(t, movie.folder)
		if err := os.WriteFile(filepath.Join(movie.folder, "ZZZ-999.nfo"),
			[]byte(`<movie><title>Other</title><uniqueid type="num">ZZZ-999</uniqueid></movie>`), 0o644); err != nil {
			t.Fatal(err)
		}
		fanart := filepath.Join(movie.folder, "fanart.jpg")
		poster := filepath.Join(movie.folder, "poster.jpg")
		writeTestJPEG(t, fanart, 640, 360, color.NRGBA{R: 90, G: 120, B: 160, A: 255})
		seedArtworkRecord(t, env, movie, map[string]any{
			"fanart_file": fanart, "poster_file": poster, "cover_urls": []any{}, "preview_pics": []any{},
		})
		const filmID = "film-shared-repair"
		seedLinkedFilmRecord(t, env, filmID, movie.video, movie.folder)
		task := repairTask("repair-h1", movie, movie.folder, fanart, poster)
		task["preview_gap"] = true
		task["library_id"] = filmID
		id := env.seedTask(task)
		record := env.runHandlerTask(id)
		if record.String("status") != tasks.TaskSucceeded || record.String("error") != "" {
			t.Fatalf("repair status=%s error=%q logs=%v", record.String("status"), record.String("error"), record.Strings("log_tail"))
		}
		assertFilmPreviewDone(t, env, filmID, "repair-h1", movie.folder)
	})
}

func assertFilmPreviewDone(t *testing.T, env *testEnv, filmID, auxID, folder string) {
	t.Helper()
	ctx := context.Background()
	filmRecord, err := env.store.CatalogDetail(ctx, filmID)
	if err != nil || filmRecord == nil {
		t.Fatalf("linked film record %s missing: %v %v", filmID, filmRecord, err)
	}
	fields := env.svc.artwork.DetailPreviewFields(filmID, filmRecord)
	if fields.String("preview_status") != "done" || previewFramesDone(fields) <= 0 {
		t.Fatalf("linked film preview fields = %v (aux state=%v)", fields, previewStateForTask(t, env.dataDir, auxID))
	}
	state := previewStateForTask(t, env.dataDir, filmID)
	if state == nil || state["status"] != "done" {
		t.Fatalf("preview state must be stored under linked film id %s: film=%v aux=%v", filmID, state, previewStateForTask(t, env.dataDir, auxID))
	}
	target, _ := state["target"].(string)
	if !strings.Contains(filepath.ToSlash(target), "/preview-cache/") || !fileExistsTest(target) {
		t.Fatalf("shared-dir preview target = %q, want existing cache JPEG", target)
	}
	if previewStateForTask(t, env.dataDir, auxID) != nil {
		t.Fatalf("auxiliary task id %s must not own preview state", auxID)
	}
	if _, err := os.Stat(filepath.Join(folder, "preview.jpg")); err == nil {
		// A cache target is expected; a preview.jpg in the shared media folder
		// would be unsafe/incorrect.
		t.Fatalf("shared folder preview.jpg must not be written")
	}
}

func previewFramesDone(fields *httpsrv.OrderedMap) int {
	raw, _ := fields.Get("frames_done")
	switch value := raw.(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	}
	return 0
}

func fileExistsTest(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// TestAuxiliaryPreviewFailureVisibleOnLinkedFilm covers H-1 failure reporting:
// an ffprobe failure of the copy task's internal preview is written under the
// linked film id with error, so film detail preview fields report failed+error.
func TestAuxiliaryPreviewFailureVisibleOnLinkedFilm(t *testing.T) {
	env := newTestEnvWith(t, func(d *Deps) {
		d.Artwork = artwork.New(artwork.Deps{DataDir: d.DataDir, Tasks: d.Tasks, FFmpeg: failingProbePreviewFFmpeg()})
	})
	movie := seedMovie(t, env, testDefaultNFO)
	addSharedSiblingVideo(t, movie.folder)
	const filmID = "film-shared-fail"
	seedLinkedFilmRecord(t, env, filmID, movie.video, movie.folder)
	runner, _ := copySidecarStub(t, map[string]any{
		"ok": true, "attempts": []any{}, "source": "dmm", "source_url": "",
		"source_version": map[string]any{}, "plot": "あらすじ",
		"translated_plot": "", "translation_error": "", "translation_engine": "",
	})
	env.svc.copySidecar = runner
	task := copyTask("copy-h1-fail", movie, "ABC-123", map[string]any{"preview_gap": true, "library_id": filmID})
	id := env.seedTask(task)
	record := env.runHandlerTask(id)
	if record.String("status") != tasks.TaskSucceeded {
		t.Fatalf("copy task status=%s (preview failure must stay log-only for the primary)", record.String("status"))
	}
	ctx := context.Background()
	filmRecord, err := env.store.CatalogDetail(ctx, filmID)
	if err != nil || filmRecord == nil {
		t.Fatalf("film record: %v %v", filmRecord, err)
	}
	fields := env.svc.artwork.DetailPreviewFields(filmID, filmRecord)
	if fields.String("preview_status") != "failed" || strings.TrimSpace(fields.String("preview_error")) == "" {
		t.Fatalf("linked film failure preview fields = %v", fields)
	}
	state := previewStateForTask(t, env.dataDir, filmID)
	if state == nil || state["status"] != "failed" || strings.TrimSpace(stringOfAny(state["error"])) == "" {
		t.Fatalf("linked film failure state = %v", state)
	}
	if previewStateForTask(t, env.dataDir, "copy-h1-fail") != nil {
		t.Fatal("failure state must not be stored under auxiliary task id")
	}
}

func stringOfAny(value any) string {
	text, _ := value.(string)
	return text
}

// TestAuxiliaryPreviewCancelStopsBlockedPreview covers H-2 for copy / actor /
// repair: a blocked ffmpeg is stopped when Cancel returns true, the handler
// finishes with cancelled (never succeeded), and no preview output is left.
func TestAuxiliaryPreviewCancelStopsBlockedPreview(t *testing.T) {
	runCancelCase := func(t *testing.T, setup func(t *testing.T, env *testEnv) string) {
		t.Helper()
		ff, started, finished := blockingPreviewFFmpeg(t)
		env := newTestEnvWith(t, func(d *Deps) {
			d.Artwork = artwork.New(artwork.Deps{DataDir: d.DataDir, Tasks: d.Tasks, FFmpeg: ff})
		})
		id := setup(t, env)
		record := env.record(id)
		done := make(chan error, 1)
		go func() {
			done <- env.manager.RunTask(context.Background(), record)
		}()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			rec := env.record(id)
			t.Fatalf("preview extraction never started: status=%s error=%q logs=%v", rec.Status(), rec.String("error"), rec.Strings("log_tail"))
		}
		cancelled, err := env.manager.Cancel(context.Background(), id)
		if err != nil || !cancelled {
			t.Fatalf("Cancel = (%v, %v), want true", cancelled, err)
		}
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Fatal("blocked preview ffmpeg did not exit after cancel")
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("RunTask: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("handler did not finish after cancel")
		}
		final := env.record(id)
		if final.Status() != tasks.TaskCancelled || final.String("error") != "" {
			t.Fatalf("final status=%s error=%q, want cancelled/empty", final.Status(), final.String("error"))
		}
		if logs := strings.Join(final.Strings("log_tail"), "\n"); strings.Contains(logs, "本地预览图已生成") {
			t.Fatalf("cancelled task logged preview success: %v", final.Strings("log_tail"))
		}
		state := previewStateForTask(t, env.dataDir, id)
		if state != nil && state["status"] == "done" {
			t.Fatalf("cancelled preview reached done: %v", state)
		}
	}

	t.Run("copy", func(t *testing.T) {
		runCancelCase(t, func(t *testing.T, env *testEnv) string {
			movie := seedMovie(t, env, testDefaultNFO)
			runner, _ := copySidecarStub(t, map[string]any{
				"ok": true, "attempts": []any{}, "source": "dmm", "source_url": "",
				"source_version": map[string]any{}, "plot": "あらすじ",
				"translated_plot": "", "translation_error": "", "translation_engine": "",
			})
			env.svc.copySidecar = runner
			task := copyTask("copy-cancel-h2", movie, "ABC-123", map[string]any{"preview_gap": true})
			return env.seedTask(task)
		})
	})

	t.Run("actor_backfill", func(t *testing.T) {
		runCancelCase(t, func(t *testing.T, env *testEnv) string {
			movie := seedMovie(t, env, actorGapNFO)
			runner, _ := actorSidecarStub(t, actorFilledPayload("javdbfix", "演员甲"))
			env.svc.actorSidecar = runner
			task := actorBackfillTask("actor-cancel-h2", movie, "ABC-123", map[string]any{"preview_gap": true})
			return env.seedTask(task)
		})
	})

	t.Run("artwork_repair", func(t *testing.T) {
		runCancelCase(t, func(t *testing.T, env *testEnv) string {
			movie := seedMovie(t, env, testPlotNFO)
			fanart := filepath.Join(movie.folder, "fanart.jpg")
			poster := filepath.Join(movie.folder, "poster.jpg")
			writeTestJPEG(t, fanart, 640, 360, color.NRGBA{R: 90, G: 120, B: 160, A: 255})
			seedArtworkRecord(t, env, movie, map[string]any{
				"fanart_file": fanart, "poster_file": poster, "cover_urls": []any{}, "preview_pics": []any{},
			})
			task := repairTask("repair-cancel-h2", movie, movie.folder, fanart, poster)
			task["preview_gap"] = true
			return env.seedTask(task)
		})
	})
}

// TestPreviewStepDeleteDuringPreviewDoesNotReinsert covers the deletion branch
// of H-2: deleting the task row during the blocked preview stops the preview
// and the handler never re-inserts a succeeded row.
func TestPreviewStepDeleteDuringPreviewDoesNotReinsert(t *testing.T) {
	ff, started, finished := blockingPreviewFFmpeg(t)
	env := newTestEnvWith(t, func(d *Deps) {
		d.Artwork = artwork.New(artwork.Deps{DataDir: d.DataDir, Tasks: d.Tasks, FFmpeg: ff})
	})
	movie := seedMovie(t, env, testDefaultNFO)
	runner, _ := copySidecarStub(t, map[string]any{
		"ok": true, "attempts": []any{}, "source": "dmm", "source_url": "",
		"source_version": map[string]any{}, "plot": "あらすじ",
		"translated_plot": "", "translation_error": "", "translation_engine": "",
	})
	env.svc.copySidecar = runner
	id := env.seedTask(copyTask("copy-delete-h2", movie, "ABC-123", map[string]any{"preview_gap": true}))
	done := make(chan error, 1)
	go func() { done <- env.manager.RunTask(context.Background(), env.record(id)) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("preview extraction never started")
	}
	if _, err := env.store.Delete(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked preview ffmpeg did not exit after delete")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunTask: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not finish after delete")
	}
	if record, err := env.store.Record(context.Background(), id, false); err != nil || record != nil {
		t.Fatalf("deleted task was re-inserted: record=%v err=%v", record, err)
	}
}
