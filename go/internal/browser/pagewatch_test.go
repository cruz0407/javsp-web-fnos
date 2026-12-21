package browser

import (
	"testing"

	"javsp-go/internal/sidecar"
)

func f64(v float64) *float64 { return &v }

func completeState(interactive bool, resources int) *PageState {
	return &PageState{Ready: "complete", Title: "Just a moment...", Text: "checking", Resources: resources, Interactive: interactive}
}

func TestFrozenConstants(t *testing.T) {
	// The task freezes 150/6/4/120/240/120/30; they must come from sidecar.
	if sidecar.ChallengeNoProgressWindow != 150 || sidecar.EmptyStallAfter != 6 || sidecar.ReadFailureGrace != 4 ||
		sidecar.SessionExtensionSeconds != 120 || sidecar.SessionExtensionLimit != 240 ||
		sidecar.ManualFallbackSeconds != 120 || sidecar.ManualFallbackMinBudget != 30 {
		t.Fatalf("frozen constants drifted: %v/%v/%v/%v/%v/%v/%v",
			sidecar.ChallengeNoProgressWindow, sidecar.EmptyStallAfter, sidecar.ReadFailureGrace,
			sidecar.SessionExtensionSeconds, sidecar.SessionExtensionLimit,
			sidecar.ManualFallbackSeconds, sidecar.ManualFallbackMinBudget)
	}
}

func TestPageWatchLogin(t *testing.T) {
	w := NewPageWatch(nil)
	now := 10.0
	w.Observe("challenge", completeState(false, 1), now)
	w.Observe("empty", nil, now+1)
	if got := w.Observe("login", nil, now+2); got != "interactive" {
		t.Fatalf("login verdict = %q", got)
	}
	if w.challengeSince != nil || w.emptySince != nil {
		t.Fatal("login must clear challenge/empty clocks")
	}
}

func TestPageWatchChallengeNoLiveProbe(t *testing.T) {
	w := NewPageWatch(f64(1000))
	// No live probe: never declare stalled, keep the conservative wait.
	if got := w.Observe("challenge", nil, 10); got != "interactive" {
		t.Fatalf("no-probe verdict = %q", got)
	}
}

func TestPageWatchChallengeInteractive(t *testing.T) {
	w := NewPageWatch(f64(1000))
	if got := w.Observe("challenge", completeState(true, 1), 10); got != "interactive" {
		t.Fatalf("interactive verdict = %q", got)
	}
}

func TestPageWatchChallengeStillLoading(t *testing.T) {
	w := NewPageWatch(f64(1000))
	state := &PageState{Ready: "loading", Title: "t", Text: "x"}
	if got := w.Observe("challenge", state, 10); got != "loading" {
		t.Fatalf("loading verdict = %q", got)
	}
}

func TestPageWatchChallengeManualAtDeadline(t *testing.T) {
	w := NewPageWatch(f64(100))
	if got := w.Observe("challenge", completeState(false, 1), 100); got != "manual" {
		t.Fatalf("deadline verdict = %q", got)
	}
	if got := w.Observe("challenge", completeState(false, 1), 101); got != "manual" {
		t.Fatalf("past-deadline verdict = %q", got)
	}
}

func TestPageWatchChallengeProgressing(t *testing.T) {
	w := NewPageWatch(f64(10_000))
	// Signature changes (resources grow) keep it loading far past 150s:
	// automatic solving never prompts the operator.
	for i := 0; i < 10; i++ {
		now := float64(i * 60)
		if got := w.Observe("challenge", completeState(false, i), now); got != "loading" {
			t.Fatalf("progressing verdict at %v = %q", now, got)
		}
	}
	// Title/text changes also count as progress.
	w2 := NewPageWatch(f64(10_000))
	w2.Observe("challenge", &PageState{Ready: "complete", Title: "a"}, 0)
	if got := w2.Observe("challenge", &PageState{Ready: "complete", Title: "b"}, 200); got != "loading" {
		t.Fatalf("title-change verdict = %q", got)
	}
}

func TestPageWatchChallengeStalled(t *testing.T) {
	// Budget 300: at exactly now=150 with an unchanged signature since 0,
	// none of the three progressing clauses holds -> stalled.
	w := NewPageWatch(f64(300))
	if got := w.Observe("challenge", completeState(false, 1), 0); got != "loading" {
		t.Fatalf("first verdict = %q", got)
	}
	if got := w.Observe("challenge", completeState(false, 1), 150); got != "stalled" {
		t.Fatalf("stalled verdict = %q", got)
	}
}

func TestPageWatchShortBudgetNeverStalled(t *testing.T) {
	// A budget shorter than the no-progress window ends through the caller's
	// deadline/fallback instead of being classified stalled.
	w := NewPageWatch(f64(100))
	w.Observe("challenge", completeState(false, 1), 0)
	if got := w.Observe("challenge", completeState(false, 1), 90); got != "loading" {
		t.Fatalf("short-budget verdict = %q", got)
	}
}

func TestPageWatchEmpty(t *testing.T) {
	w := NewPageWatch(nil)
	if got := w.Observe("empty", nil, 0); got != "loading" {
		t.Fatalf("empty first = %q", got)
	}
	if got := w.Observe("empty", nil, 5.9); got != "loading" {
		t.Fatalf("empty before grace = %q", got)
	}
	if got := w.Observe("empty", nil, 6); got != "empty-stalled" {
		t.Fatalf("empty at grace = %q", got)
	}
	// A page still loading is natural loading, not a stall.
	w2 := NewPageWatch(nil)
	w2.Observe("empty", nil, 0)
	if got := w2.Observe("empty", &PageState{Ready: "loading"}, 10); got != "loading" {
		t.Fatalf("empty loading = %q", got)
	}
	if w2.emptySince == nil || *w2.emptySince != 0 {
		t.Fatal("loading page must not restart the empty clock")
	}
}

func TestPageWatchUnknownProblem(t *testing.T) {
	w := NewPageWatch(nil)
	if got := w.Observe("whatever", nil, 0); got != "interactive" {
		t.Fatalf("unknown verdict = %q", got)
	}
}

func TestPageWatchReadFailureGrace(t *testing.T) {
	w := NewPageWatch(nil)
	if w.ReadFailed(100) {
		t.Fatal("first read failure must be transient")
	}
	if w.ReadFailed(103.9) {
		t.Fatal("failure inside grace must stay transient")
	}
	if !w.ReadFailed(104) {
		t.Fatal("failure at 4s grace must end the session")
	}
	w.ReadOK()
	if w.ReadFailed(200) {
		t.Fatal("ReadOK must restart the grace")
	}
}

func TestPageWatchReset(t *testing.T) {
	w := NewPageWatch(f64(1000))
	w.Observe("challenge", completeState(false, 1), 10)
	w.ReadFailed(20)
	w.Reset(true)
	if w.challengeSince == nil {
		t.Fatal("keepChallenge must preserve challengeSince")
	}
	if w.emptySince != nil || w.signature != nil || w.changedAt != nil || w.readErrorSince != nil {
		t.Fatal("reset must clear progress/read clocks")
	}
	w.Reset(false)
	if w.challengeSince != nil {
		t.Fatal("plain reset must clear challengeSince")
	}
}

func TestPageWatchSignatureComponents(t *testing.T) {
	// Each signature component (ready/title/text/resources/interactive)
	// refreshes changedAt independently.
	base := PageState{Ready: "complete", Title: "t", Text: "x", Resources: 1, Interactive: false}
	mutations := []func(s *PageState){
		func(s *PageState) { s.Ready = "interactive" },
		func(s *PageState) { s.Title = "t2" },
		func(s *PageState) { s.Text = "x2" },
		func(s *PageState) { s.Resources = 2 },
		func(s *PageState) { s.Interactive = true },
	}
	for i, mutate := range mutations {
		w := NewPageWatch(f64(10_000))
		w.Observe("challenge", &base, 0)
		changed := base
		mutate(&changed)
		w.Observe("challenge", &changed, 200)
		if w.changedAt == nil || *w.changedAt != 200 {
			t.Fatalf("mutation %d did not refresh changedAt", i)
		}
	}
}
func TestPageWatchChallengeSelfReloadIsNotProgress(t *testing.T) {
	w := NewPageWatch(f64(1000))
	stalledAt := -1.0
	for i := 0; i < 800; i++ {
		now := float64(i) * 0.25
		// A Cloudflare challenge page reloading itself: a new document
		// (TimeOrigin) with a new Ray ID and resource count each time.
		state := &PageState{
			Ready: "complete", Title: "Just a moment...",
			Text:     "正在进行安全验证 Ray ID: " + string(rune('a'+i%26)),
			Resources: 3 + i%4, TimeOrigin: 1700000000000 + float64(i),
		}
		if got := w.Observe("challenge", state, now); got == "stalled" && stalledAt < 0 {
			stalledAt = now
		}
	}
	if stalledAt < sidecar.ChallengeNoProgressWindow || stalledAt >= sidecar.ChallengeNoProgressWindow+5 {
		t.Fatalf("self-reload challenge stalled at %v, want ~%v", stalledAt, sidecar.ChallengeNoProgressWindow)
	}
}
