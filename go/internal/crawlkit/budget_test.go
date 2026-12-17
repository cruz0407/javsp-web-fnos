package crawlkit

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRoundBudgetMatchesPythonFormula(t *testing.T) {
	cases := []struct {
		name    string
		network NetworkBudget
		want    float64
	}{
		{"base", NetworkBudget{Retry: 3, TimeoutSeconds: 10}, 30},
		{"flaresolverr", NetworkBudget{Retry: 3, TimeoutSeconds: 10, FlareSolverrEnabled: true, FlareSolverrTimeout: 60}, 30 + 2*(60+15)},
		{"manual", NetworkBudget{Retry: 3, TimeoutSeconds: 10, ManualBrowserEnabled: true, ManualBrowserTimeout: 180}, 30 + 2*(180+5)},
		{"both", NetworkBudget{Retry: 2, TimeoutSeconds: 5, FlareSolverrEnabled: true, FlareSolverrTimeout: 30, ManualBrowserEnabled: true, ManualBrowserTimeout: 60}, 10 + 2*45 + 2*65},
		{"defaults_when_enabled_zero", NetworkBudget{Retry: 1, TimeoutSeconds: 10, FlareSolverrEnabled: true, ManualBrowserEnabled: true}, 10 + 2*75 + 2*185},
	}
	for _, tc := range cases {
		if got := RoundBudget(tc.network); got != tc.want {
			t.Errorf("%s: RoundBudget = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRequestTimeoutAndDeadlineHelpers(t *testing.T) {
	ctx := context.Background()
	connect, read, err := RequestTimeout(ctx, 30)
	if err != nil {
		t.Fatal(err)
	}
	if connect != 10*time.Second || read != 30*time.Second {
		t.Fatalf("no deadline timeout = %v/%v, want 10s/30s", connect, read)
	}
	deadlineCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	connect, read, err = RequestTimeout(deadlineCtx, 30)
	if err != nil {
		t.Fatal(err)
	}
	if connect < 4*time.Second || connect > 5*time.Second || read < 4*time.Second || read > 5*time.Second {
		t.Fatalf("deadline timeout = %v/%v, want ~5s", connect, read)
	}
	remaining, err := RemainingSeconds(context.Background(), 12)
	if err != nil || remaining != 12 {
		t.Fatalf("remaining default = %v, %v", remaining, err)
	}
	expired, cancelExpired := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancelExpired()
	if _, _, err := RequestTimeout(expired, 30); !errors.Is(err, ErrNetworkDeadline) {
		t.Fatalf("expired error = %v", err)
	}
	if err := DeadlineSleep(expired, 0.1); !errors.Is(err, ErrNetworkDeadline) {
		t.Fatalf("deadline sleep error = %v", err)
	}
	short, cancelShort := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancelShort()
	if err := DeadlineSleep(short, 1); !errors.Is(err, ErrNetworkDeadline) {
		t.Fatalf("sleep past deadline = %v", err)
	}
	// WithNetworkDeadline respects an ancestor's earlier deadline.
	ancestor, cancelAncestor := context.WithTimeout(ctx, 2*time.Second)
	defer cancelAncestor()
	derived, cancelDerived := WithNetworkDeadline(ancestor, 60)
	defer cancelDerived()
	dDeadline, _ := derived.Deadline()
	aDeadline, _ := ancestor.Deadline()
	if dDeadline.After(aDeadline) {
		t.Fatal("derived deadline exceeded ancestor")
	}
}
