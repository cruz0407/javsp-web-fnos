package dlmgr

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestValidateWrapFolderName(t *testing.T) {
	valid := []struct {
		raw  string
		want string
	}{
		{"ABC-123", "ABC-123"},
		{"中文 标题", "中文 标题"},
		{"  中文 合集  ", "中文 合集"},
		{"日本語 タイトル 2026", "日本語 タイトル 2026"},
		{strings.Repeat("影", 200), strings.Repeat("影", 200)},
	}
	for _, tc := range valid {
		got, err := validateWrapFolderName(tc.raw)
		if err != nil || got != tc.want {
			t.Fatalf("validateWrapFolderName(%q) = %q, %v; want %q", tc.raw, got, err, tc.want)
		}
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"spaces", "   "},
		{"slash", "a/b"},
		{"backslash", `a\b`},
		{"parent", ".."},
		{"dot", "."},
		{"traversal", "../evil"},
		{"embedded-dotdot", "a..b"},
		{"nul", "a\x00b"},
		{"newline", "a\nb"},
		{"tab", "a\tb"},
		{"del", "a\x7fb"},
		{"c1-control", "a\u0085b"},
		{"too-long", strings.Repeat("影", 201)},
		{"too-long-ascii", strings.Repeat("a", 201)},
	}
	for _, tc := range invalid {
		if got, err := validateWrapFolderName(tc.raw); err == nil {
			t.Fatalf("%s: validateWrapFolderName(%q) = %q, want error", tc.name, tc.raw, got)
		}
	}
}

func TestCreateJobWrapFolderRejectsUnsafeNameWithoutRemoteCall(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	env.service.mu.Lock()
	before := env.service.createCalls
	env.service.mu.Unlock()

	for _, name := range []string{"../evil", "a/b", `a\b`, "bad\x00name", "bad\nname", strings.Repeat("a", 201)} {
		_, _, httpErr := svc.CreateJob(ctx, CreateRequest{
			Magnet: testMagnet, Name: name,
			Selection: Selection{FileIndexes: []int{0}}, WrapFolder: true,
		})
		if httpErr == nil || httpErr.Status != http.StatusBadRequest || !strings.Contains(httpErr.Detail, "同名文件夹") {
			t.Fatalf("name %q wrap error = %+v, want 400 with 同名文件夹 hint", name, httpErr)
		}
	}
	env.service.mu.Lock()
	after := env.service.createCalls
	env.service.mu.Unlock()
	if after != before {
		t.Fatalf("rejected wrap_folder_name still contacted the remote service: before=%d after=%d", before, after)
	}
}

func TestCreateJobWrapFolderForwardsSafeUnicodeAndKeepsDisplayNameSeparate(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, false, 0)
	svc := env.newService()

	_, _, httpErr := svc.CreateJob(ctx, CreateRequest{
		Magnet: testMagnet, Name: "  中文 合集  ",
		Selection: Selection{FileIndexes: []int{0}}, WrapFolder: true,
	})
	if httpErr != nil {
		t.Fatalf("valid unicode wrap failed: %+v", httpErr)
	}
	env.service.mu.Lock()
	last := env.service.lastCreate
	env.service.mu.Unlock()
	if last["wrap_folder_name"] != "中文 合集" || last["name"] != "中文 合集" {
		t.Fatalf("unicode wrap_folder_name/name = %+v", last)
	}

	// Without the same-name folder the name is display-only: path-like title
	// text stays accepted and no wrap_folder_name is sent.
	_, _, httpErr = svc.CreateJob(ctx, CreateRequest{
		Magnet: testMagnet, Name: "A/B 标题",
		Selection: Selection{FileIndexes: []int{0}},
	})
	if httpErr != nil {
		t.Fatalf("display-only name should remain accepted: %+v", httpErr)
	}
	env.service.mu.Lock()
	last = env.service.lastCreate
	env.service.mu.Unlock()
	if last["name"] != "A/B 标题" {
		t.Fatalf("display name = %v, want path-like title preserved", last["name"])
	}
	if _, ok := last["wrap_folder_name"]; ok {
		t.Fatalf("wrap_folder_name must stay omitted without wrap_folder: %+v", last)
	}
}

func TestCreateJobExplicitWrapFolderNameWinsAndStaysSeparateFromDisplayName(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, false, 0)
	svc := env.newService()

	_, _, httpErr := svc.CreateJob(ctx, CreateRequest{
		Magnet: testMagnet, Name: "显示标题 / 保留",
		WrapFolderName: "  LAFBD-41.H265  ",
		Selection:      Selection{FileIndexes: []int{0}}, WrapFolder: true,
	})
	if httpErr != nil {
		t.Fatalf("explicit wrap_folder_name rejected: %+v", httpErr)
	}
	env.service.mu.Lock()
	last := env.service.lastCreate
	env.service.mu.Unlock()
	if last["wrap_folder_name"] != "LAFBD-41.H265" || last["name"] != "显示标题 / 保留" {
		t.Fatalf("explicit wrap_folder_name/name = %+v", last)
	}

	// Invalid explicit folder names are rejected before any remote call even
	// when the display name itself is a valid folder candidate.
	env.service.mu.Lock()
	before := env.service.createCalls
	env.service.mu.Unlock()
	for _, bad := range []string{"../evil", "a/b", `a\b`, "a..b", "bad\x00name", "bad\nname"} {
		_, _, httpErr := svc.CreateJob(ctx, CreateRequest{
			Magnet: testMagnet, Name: "Valid Display",
			WrapFolderName: bad, Selection: Selection{FileIndexes: []int{0}}, WrapFolder: true,
		})
		if httpErr == nil || httpErr.Status != http.StatusBadRequest || !strings.Contains(httpErr.Detail, "同名文件夹") {
			t.Fatalf("explicit folder %q error = %+v, want 400 with 同名文件夹 hint", bad, httpErr)
		}
	}
	env.service.mu.Lock()
	after := env.service.createCalls
	env.service.mu.Unlock()
	if after != before {
		t.Fatalf("rejected explicit folder still contacted remote: before=%d after=%d", before, after)
	}

	// Blank explicit field falls back to the display name for old clients.
	_, _, httpErr = svc.CreateJob(ctx, CreateRequest{
		Magnet: "magnet:?xt=urn:btih:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB&dn=Fallback",
		Name:   "Fallback Display", WrapFolderName: "   ",
		Selection: Selection{FileIndexes: []int{0}}, WrapFolder: true,
	})
	if httpErr != nil {
		t.Fatalf("blank explicit fallback failed: %+v", httpErr)
	}
	env.service.mu.Lock()
	last = env.service.lastCreate
	env.service.mu.Unlock()
	if last["wrap_folder_name"] != "Fallback Display" {
		t.Fatalf("blank explicit fallback = %+v", last)
	}
}

func TestCreateJobIdempotencyUsesExplicitWrapFolderName(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, false, 0)
	svc := env.newService()
	magnet := "magnet:?xt=urn:btih:CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC&dn=IdemWrap"

	first, dedup, httpErr := svc.CreateJob(ctx, CreateRequest{
		Magnet: magnet, Name: "同一显示名",
		WrapFolderName: "LAFBD-41.H265",
		Selection:      Selection{FileIndexes: []int{0}}, WrapFolder: true,
	})
	if httpErr != nil || dedup || first.ID == "" {
		t.Fatalf("first explicit wrap failed: %+v dedup=%v err=%+v", first, dedup, httpErr)
	}
	again, dedupAgain, httpErr := svc.CreateJob(ctx, CreateRequest{
		Magnet: magnet, Name: "同一显示名",
		WrapFolderName: "LAFBD-41.H265",
		Selection:      Selection{FileIndexes: []int{0}}, WrapFolder: true,
	})
	if httpErr != nil || !dedupAgain || again.ID != first.ID {
		t.Fatalf("same explicit folder must dedup: %+v dedup=%v err=%+v", again, dedupAgain, httpErr)
	}
	other, dedupOther, httpErr := svc.CreateJob(ctx, CreateRequest{
		Magnet: magnet, Name: "同一显示名",
		WrapFolderName: "LAFBD-41.H266",
		Selection:      Selection{FileIndexes: []int{0}}, WrapFolder: true,
	})
	if httpErr != nil {
		t.Fatalf("different explicit folder failed: %+v", httpErr)
	}
	if dedupOther || other.ID == first.ID {
		t.Fatalf("different explicit folder must not collide: %+v vs %+v", other, first)
	}
	// Plain submission with the same display name is a third distinct job.
	plain, dedupPlain, httpErr := svc.CreateJob(ctx, CreateRequest{
		Magnet: magnet, Name: "同一显示名", Selection: Selection{FileIndexes: []int{0}},
	})
	if httpErr != nil || dedupPlain || plain.ID == first.ID || plain.ID == other.ID {
		t.Fatalf("plain submission must not collide with wrapped ones: %+v dedup=%v err=%+v", plain, dedupPlain, httpErr)
	}
}
