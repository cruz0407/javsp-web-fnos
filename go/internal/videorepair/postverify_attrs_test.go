package videorepair

import (
	"bytes"
	"context"
	"os"
	"runtime"
	"testing"
)

// 368: after 360 made candidate owner/mode/xattr/ACL preservation best effort,
// post-install verification and installed-needs_attention reconciliation must
// not treat an attribute delta (notably the fnOS system.trim_acl mode
// projection re-applying the source mode on the official path) as an identity
// mismatch. Stable identity fields stay strict, and a previously collapsed
// needs_attention commit (JUR-020) reconciles automatically on the next
// startup through the metadata fast path.

// projectedSourceMode is the mode a vendor ACL projection re-applies to the
// installed official path. POSIX runs use the JUR-020 source mode 0705; the
// Windows test sandbox only exposes the read-only bit through os.Chmod.
func projectedSourceMode() os.FileMode {
	if runtime.GOOS == "windows" {
		return 0o444
	}
	return 0o705
}

// simulateInstalledAttrProjection reproduces the 360 best-effort shape on an
// installed fixture: the candidate was recorded with a mode that could not be
// converged to the source mode, and after the atomic replace the official path
// reports the source's projected mode. It records that source mode in the
// original snapshot and returns the mode the filesystem actually reports.
func simulateInstalledAttrProjection(t *testing.T, f *installedFixture) uint32 {
	t.Helper()
	if err := os.Chmod(f.target, projectedSourceMode()); err != nil {
		t.Fatalf("chmod installed target: %v", err)
	}
	info, err := os.Lstat(f.target)
	if err != nil {
		t.Fatalf("stat installed target: %v", err)
	}
	projected := statFromInfo(info).Mode
	if projected == f.outputMeta.Mode {
		t.Fatalf("simulation did not move the installed mode: projected=%o output=%o", projected, f.outputMeta.Mode)
	}
	f.originalMeta.Mode = projected
	return projected
}

func TestSameInstalledTargetMetaModeBestEffort(t *testing.T) {
	// JUR-020 ledger shape: output_meta mode=33216 (0100700), original_meta
	// mode=33221 (0100705).
	output := FileMeta{Dev: 7, Ino: 1108788, Size: 6363983498, MTimeNS: 1_700_000_000_000_000_000,
		CTimeNS: 1_700_000_000_000_000_001, Mode: 33216, UID: 0, GID: 0, Nlink: 1}
	original := FileMeta{Dev: 7, Ino: 837186, Size: 6360581447, MTimeNS: 1_699_000_000_000_000_000,
		CTimeNS: 1_699_000_000_000_000_001, Mode: 33221, UID: 0, GID: 0, Nlink: 1}

	// The recorded output mode still matches.
	if !sameInstalledTargetMeta(output, output, original) {
		t.Fatal("recorded output mode must stay acceptable")
	}
	// A vendor ACL projection re-applying the source mode (0705) is a safe
	// attribute delta, and a read-induced ctime move stays tolerated (356).
	projected := output
	projected.Mode = original.Mode
	projected.CTimeNS += 5_000_000
	if !sameInstalledTargetMeta(projected, output, original) {
		t.Fatal("source-projected mode must be tolerated as a best-effort attribute delta")
	}
	// Any other mode, including a special permission bit, is a real change.
	for _, mode := range []uint32{0100755, 0100600, 0100700 | 0o4000, 0100705 | 0o4000, 0100000} {
		bad := output
		bad.Mode = mode
		if sameInstalledTargetMeta(bad, output, original) {
			t.Fatalf("mode %o must be rejected as an identity mismatch", mode)
		}
	}
	// Without a recorded source mode the strict output-mode comparison holds.
	if sameInstalledTargetMeta(projected, output, FileMeta{}) {
		t.Fatal("missing original snapshot must disable the mode tolerance")
	}
	// Every immutable identity field stays strict, even with a tolerated mode.
	changes := map[string]func(*FileMeta){
		"dev":   func(m *FileMeta) { m.Dev++ },
		"ino":   func(m *FileMeta) { m.Ino++ },
		"size":  func(m *FileMeta) { m.Size++ },
		"mtime": func(m *FileMeta) { m.MTimeNS++ },
		"uid":   func(m *FileMeta) { m.UID++ },
		"gid":   func(m *FileMeta) { m.GID++ },
		"nlink": func(m *FileMeta) { m.Nlink++ },
	}
	for name, mutate := range changes {
		bad := projected
		mutate(&bad)
		if sameInstalledTargetMeta(bad, output, original) {
			t.Fatalf("installed verification must reject a %s change", name)
		}
	}
}

func TestPostReplaceBestEffortAttrProjectionPasses(t *testing.T) {
	f := newInstalledFixture(t, true, false)
	projected := simulateInstalledAttrProjection(t, f)
	job := f.seed("post_verifying", "installed", "", "")
	// The staging xattr snapshot also differs from what the official path
	// reports after install (360 best effort).
	f.work.preparedAttrs = map[string][]byte{"user.javsp368": []byte("staged")}

	keep := true
	f.m.postReplace(context.Background(), job, f.commit(), f.work, &f.plan, f.outputMeta, f.backupMeta, f.originalMeta, f.outputSHA, f.sourceSHA, &keep)

	got := f.job()
	if got.Status != "success" || got.ErrorCode != "" {
		t.Fatalf("attribute-projected install must pass post_verify (projected=%o): %+v", projected, got)
	}
	if saved := f.commit(); saved.Phase != "cleaned" || saved.BackupState != "deleted" {
		t.Fatalf("policy cleanup must still run after the attribute warning: %+v", saved)
	}
	if _, err := os.Lstat(f.backupPath()); !os.IsNotExist(err) {
		t.Fatalf("backup should be deleted per policy: %v", err)
	}
	if data, err := os.ReadFile(f.target); err != nil || !bytes.Equal(data, f.outputBytes) {
		t.Fatalf("installed target must not be rewritten: %v", err)
	}
	if f.quickCalls != 1 || f.refreshCalls != 1 || f.deleteCalls != 1 {
		t.Fatalf("unexpected work quick=%d refresh=%d delete=%d", f.quickCalls, f.refreshCalls, f.deleteCalls)
	}
	evs := f.events()
	if !hasEvent(evs, "post_verify", "attr_best_effort_warning") {
		t.Fatalf("attribute delta must be recorded as a safe warning: %+v", evs)
	}
	if hasEvent(evs, "post_verify", "identity_mismatch") {
		t.Fatalf("attribute delta must not be an identity mismatch: %+v", evs)
	}
	if !hasEvent(evs, "post_verify", "passed") || !hasEvent(evs, "cleanup", "deleted") {
		t.Fatalf("missing pass/cleanup events: %+v", evs)
	}
}

func TestPostReplaceRejectsRealIdentityChanges(t *testing.T) {
	t.Run("mode matching neither snapshot", func(t *testing.T) {
		f := newInstalledFixture(t, true, false)
		simulateInstalledAttrProjection(t, f)
		// Record a source mode that is neither the output mode nor the mode the
		// official path now reports: this is a real permission change.
		f.originalMeta.Mode = f.outputMeta.Mode ^ 0o100
		job := f.seed("post_verifying", "installed", "", "")
		keep := true
		f.m.postReplace(context.Background(), job, f.commit(), f.work, &f.plan, f.outputMeta, f.backupMeta, f.originalMeta, f.outputSHA, f.sourceSHA, &keep)
		got := f.job()
		if got.Status != "needs_attention" || got.ErrorCode != string(CodeSourceChanged) ||
			got.ErrorDetail != "正式路径身份与已安装候选不一致，原片备份仍在" {
			t.Fatalf("real mode change must stay needs_attention: %+v", got)
		}
		if !hasEvent(f.events(), "post_verify", "identity_mismatch") {
			t.Fatalf("missing identity_mismatch audit: %+v", f.events())
		}
		if f.deleteCalls != 0 {
			t.Fatal("must not delete the backup on an identity mismatch")
		}
		if _, err := os.Lstat(f.backupPath()); err != nil {
			t.Fatal("backup must remain")
		}
		if data, err := os.ReadFile(f.target); err != nil || !bytes.Equal(data, f.outputBytes) {
			t.Fatalf("installed target must not be rewritten: %v", err)
		}
	})

	mutations := map[string]func(*FileMeta){
		"dev":   func(m *FileMeta) { m.Dev++ },
		"ino":   func(m *FileMeta) { m.Ino++ },
		"size":  func(m *FileMeta) { m.Size++ },
		"mtime": func(m *FileMeta) { m.MTimeNS++ },
		"uid":   func(m *FileMeta) { m.UID++ },
		"gid":   func(m *FileMeta) { m.GID++ },
		"nlink": func(m *FileMeta) { m.Nlink++ },
	}
	for name, mutate := range mutations {
		t.Run("output "+name+" changed", func(t *testing.T) {
			f := newInstalledFixture(t, true, false)
			job := f.seed("post_verifying", "installed", "", "")
			meta := f.outputMeta
			mutate(&meta)
			keep := true
			f.m.postReplace(context.Background(), job, f.commit(), f.work, &f.plan, meta, f.backupMeta, f.originalMeta, f.outputSHA, f.sourceSHA, &keep)
			got := f.job()
			if got.Status != "needs_attention" || got.ErrorCode != string(CodeSourceChanged) {
				t.Fatalf("%s change must stay needs_attention: %+v", name, got)
			}
			if !hasEvent(f.events(), "post_verify", "identity_mismatch") {
				t.Fatalf("missing identity_mismatch audit for %s: %+v", name, f.events())
			}
			if f.deleteCalls != 0 {
				t.Fatal("must not delete the backup on an identity mismatch")
			}
		})
	}
}

// TestRecoverJUR020ShapeReconciles covers the production shape: a commit whose
// phase was already collapsed to needs_attention by an earlier definitive
// rejection, whose installed target reports the source-projected mode
// (0700 output_meta vs 0705 original_meta) and whose 0600 backup is still
// ready. Recovery must reconcile it to success/success_retained without
// rebuilding, restoring or re-reading whole files.
func TestRecoverJUR020ShapeReconciles(t *testing.T) {
	for _, tc := range []struct {
		name         string
		phase        string
		autoDelete   bool
		wantStatus   string
		wantPhase    string
		wantBackup   bool
		wantDelete   int
		wantAuditErr string
	}{
		{"collapsed needs_attention cleans", "needs_attention", true, "success", "cleaned", false, 1, ""},
		{"collapsed needs_attention policy off retains", "needs_attention", false, "success_retained", "verified_installed", true, 0, ""},
		{"installed phase cleans", "installed", true, "success", "cleaned", false, 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInstalledFixture(t, tc.autoDelete, false)
			projected := simulateInstalledAttrProjection(t, f)
			f.seed("needs_attention", tc.phase, string(CodeSourceChanged), "正式路径身份与已安装候选不一致，原片备份仍在")

			f.m.recoverCommitted(context.Background())

			got := f.job()
			if got.Status != tc.wantStatus || got.ErrorCode != tc.wantAuditErr {
				t.Fatalf("status = %s (%s), want %s (projected=%o): %+v", got.Status, got.ErrorCode, tc.wantStatus, projected, got)
			}
			saved := f.commit()
			if saved.Phase != tc.wantPhase {
				t.Fatalf("commit phase = %s, want %s: %+v", saved.Phase, tc.wantPhase, saved)
			}
			_, statErr := os.Lstat(f.backupPath())
			if tc.wantBackup && statErr != nil {
				t.Fatalf("backup must remain: %v", statErr)
			}
			if !tc.wantBackup && !os.IsNotExist(statErr) {
				t.Fatalf("backup should be deleted per policy: %v", statErr)
			}
			if data, err := os.ReadFile(f.target); err != nil || !bytes.Equal(data, f.outputBytes) {
				t.Fatalf("installed target must not be rewritten: %v", err)
			}
			if f.targetHashes != 0 || f.backupHashes != 0 {
				t.Fatalf("metadata fast path must not read whole files: target=%d backup=%d", f.targetHashes, f.backupHashes)
			}
			if f.quickCalls != 1 || f.refreshCalls != 1 || f.deleteCalls != tc.wantDelete {
				t.Fatalf("unexpected work quick=%d refresh=%d delete=%d", f.quickCalls, f.refreshCalls, f.deleteCalls)
			}
			evs := f.events()
			if !hasEvent(evs, "post_verify", "attr_best_effort_warning") {
				t.Fatalf("projected mode must be recorded as a safe warning: %+v", evs)
			}
			if hasEvent(evs, "post_verify", "reconcile_rejected") {
				t.Fatalf("attribute projection must not be rejected: %+v", evs)
			}
			if !hasEvent(evs, "post_verify", "reconciled") {
				t.Fatalf("missing reconciled audit: %+v", evs)
			}
			if tc.wantDelete == 1 && !hasEvent(evs, "cleanup", "deleted") {
				t.Fatalf("missing cleanup/deleted audit: %+v", evs)
			}
		})
	}
}

// TestRecoverJUR020CollapsedRejectsChangedTarget keeps the safety side: a
// previously collapsed needs_attention commit is only reconciled when the
// installed target still matches the recorded output identity. A real change
// keeps needs_attention, preserves the original audit and never reads whole
// files on every restart.
func TestRecoverJUR020CollapsedRejectsChangedTarget(t *testing.T) {
	for name, mutate := range map[string]func(*testing.T, *installedFixture){
		"target mtime changed": func(t *testing.T, f *installedFixture) {
			info, err := os.Lstat(f.target)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(f.target, info.ModTime(), info.ModTime().Add(1_000_000_000)); err != nil {
				t.Fatal(err)
			}
			f.outputMeta.MTimeNS = info.ModTime().UnixNano()
			f.updateCommitMeta(t, "output_meta", f.outputMeta)
		},
		"output meta inode mismatch": func(t *testing.T, f *installedFixture) {
			meta := f.outputMeta
			meta.Ino++
			f.updateCommitMeta(t, "output_meta", meta)
		},
		"backup tampered": func(t *testing.T, f *installedFixture) {
			if err := os.WriteFile(f.backupPath(), []byte("tampered-original"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newInstalledFixture(t, true, false)
			simulateInstalledAttrProjection(t, f)
			f.seed("needs_attention", "needs_attention", string(CodeSourceChanged), "正式路径身份与已安装候选不一致，原片备份仍在")
			mutate(t, f)
			targetBefore, _ := os.ReadFile(f.target)
			backupBefore, backupErr := os.ReadFile(f.backupPath())

			f.m.recoverCommitted(context.Background())

			got := f.job()
			if got.Status != "needs_attention" || got.ErrorCode != string(CodeSourceChanged) {
				t.Fatalf("changed evidence must stay needs_attention: %+v", got)
			}
			if f.deleteCalls != 0 {
				t.Fatal("must never delete with unproven evidence")
			}
			if f.targetHashes != 0 || f.backupHashes != 0 {
				t.Fatalf("collapsed needs_attention must stay on the cheap path: target=%d backup=%d", f.targetHashes, f.backupHashes)
			}
			if after, _ := os.ReadFile(f.target); !bytes.Equal(after, targetBefore) {
				t.Fatal("target must be untouched")
			}
			afterBackup, afterErr := os.ReadFile(f.backupPath())
			if (backupErr == nil) != (afterErr == nil) || !bytes.Equal(afterBackup, backupBefore) {
				t.Fatal("backup must be untouched")
			}
			if saved := f.commit(); saved.BackupState != "ready" {
				t.Fatalf("backup state must stay ready: %+v", saved)
			}
			if hasEvent(f.events(), "post_verify", "reconciled") {
				t.Fatalf("must not reconcile changed evidence: %+v", f.events())
			}
		})
	}
}
