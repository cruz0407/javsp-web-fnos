package crawlkit

import (
	"context"
	"errors"
	"math"
	"time"
)

// Network budget constants mirror javsp/network_budget.py and flaresolverr.py.
const (
	DefaultTimeout   = 30.0
	MaxResponseBytes = 16 * 1024 * 1024
)

// ErrNetworkDeadline mirrors requests.Timeout('Network operation deadline exceeded').
var ErrNetworkDeadline = errors.New("Network operation deadline exceeded")

// NetworkBudget is the slice of config.network that feeds the round budget.
type NetworkBudget struct {
	Retry                int
	TimeoutSeconds       float64
	FlareSolverrEnabled  bool
	FlareSolverrTimeout  float64
	FlareSolverrProxy    string
	ManualBrowserEnabled bool
	ManualBrowserTimeout float64
	ProxyServer          string
}

// RoundBudget mirrors parallel_crawler's timeout calculation:
//
//	retry * timeout + (flaresolverr_enabled ? 2*(flaresolverr_timeout+15) : 0)
//	+ (manual_browser_enabled ? 2*(manual_browser_timeout+5) : 0)
func RoundBudget(network NetworkBudget) float64 {
	retry := network.Retry
	if retry < 0 {
		retry = 0
	}
	total := float64(retry) * network.TimeoutSeconds
	if network.FlareSolverrEnabled {
		timeout := network.FlareSolverrTimeout
		if timeout == 0 {
			timeout = 60
		}
		total += 2 * (timeout + 15)
	}
	if network.ManualBrowserEnabled {
		timeout := network.ManualBrowserTimeout
		if timeout == 0 {
			timeout = 180
		}
		total += 2 * (timeout + 5)
	}
	return total
}

// WithNetworkDeadline mirrors network_budget.network_deadline: the effective
// deadline is now+seconds bounded by any ancestor deadline.
func WithNetworkDeadline(parent context.Context, seconds float64) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	if seconds < 0 {
		seconds = 0
	}
	deadline := time.Now().Add(time.Duration(seconds * float64(time.Second)))
	if existing, ok := parent.Deadline(); ok && existing.Before(deadline) {
		deadline = existing
	}
	return context.WithDeadline(parent, deadline)
}

// RemainingSeconds mirrors network_budget.remaining_seconds.
func RemainingSeconds(ctx context.Context, defaultTimeout float64) (float64, error) {
	if defaultTimeout <= 0 {
		defaultTimeout = DefaultTimeout
	}
	if ctx == nil {
		return defaultTimeout, nil
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return defaultTimeout, nil
	}
	remaining := time.Until(deadline).Seconds()
	if remaining > defaultTimeout {
		remaining = defaultTimeout
	}
	if remaining <= 0 {
		return 0, ErrNetworkDeadline
	}
	return remaining, nil
}

// CheckDeadline mirrors network_budget.check_deadline.
func CheckDeadline(ctx context.Context) error {
	_, err := RemainingSeconds(ctx, DefaultTimeout)
	return err
}

// RequestTimeout mirrors network_budget.request_timeout: connect timeout is
// capped at 10s and both connect/read are capped by the remaining deadline.
func RequestTimeout(ctx context.Context, configured float64) (time.Duration, time.Duration, error) {
	if configured <= 0 {
		configured = DefaultTimeout
	}
	connect := configured
	read := configured
	if connect < read {
		configured = read
	} else {
		configured = connect
	}
	remaining, err := RemainingSeconds(ctx, configured)
	if err != nil {
		return 0, 0, err
	}
	connectSeconds := math.Min(connect, math.Min(10.0, remaining))
	readSeconds := math.Min(read, remaining)
	if connectSeconds <= 0 || readSeconds <= 0 {
		return 0, 0, ErrNetworkDeadline
	}
	return time.Duration(connectSeconds * float64(time.Second)),
		time.Duration(readSeconds * float64(time.Second)), nil
}

// DeadlineSleep sleeps while respecting the context deadline and mirrors
// network_budget.deadline_sleep.
func DeadlineSleep(ctx context.Context, seconds float64) error {
	if seconds <= 0 {
		return CheckDeadline(ctx)
	}
	remaining, err := RemainingSeconds(ctx, DefaultTimeout)
	if err != nil {
		return err
	}
	if seconds >= remaining {
		return ErrNetworkDeadline
	}
	timer := time.NewTimer(time.Duration(seconds * float64(time.Second)))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ErrNetworkDeadline
	case <-timer.C:
		return CheckDeadline(ctx)
	}
}
