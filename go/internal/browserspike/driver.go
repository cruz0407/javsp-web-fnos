// Package browserspike is the standalone Phase-1 spike for 191 (P3a): it
// compares go-rod and chromedp as CDP drivers for the future Go browser
// control plane. Nothing here is imported by wire/main/providers; it only
// produces evidence for docs/reports/191-browser-spike.md.
//
// The Driver interface is deliberately tiny and matches the shape requested
// by the task: Start (launch + navigate) / HTML / URL / Eval / Cookie / Close.
package browserspike

import (
	"context"
	"time"
)

// Cookie is the driver-neutral cookie view (values are never logged by the
// spike report beyond length/booleans for cf_clearance).
type Cookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Secure   bool    `json:"secure"`
	HTTPOnly bool    `json:"http_only"`
	Expires  float64 `json:"expires"`
}

// LaunchOptions configures one browser session for a single round.
type LaunchOptions struct {
	Binary     string        // absolute path to Chrome/Chromium/Edge
	Headless   bool          // false => headed (the default for this spike)
	ProfileDir string        // fresh temp user-data-dir for this round
	TargetURL  string        // navigated to after stealth hooks are installed
	Locale     string        // default "zh-CN"
	WindowSize [2]int        // default 1280x900
	Stealth    bool          // inject the ported browser_stealth.py JS
	PlatformOS string        // "windows"|"linux"; empty = runtime.GOOS
	Timeout    time.Duration // navigation/start budget
}

// Driver is the minimal browser session seam used by the spike runner.
type Driver interface {
	// Start launches the browser (headed unless Headless), applies UA +
	// userAgentMetadata + locale + stealth hooks and navigates TargetURL.
	Start(ctx context.Context, opts LaunchOptions) error
	HTML(ctx context.Context) (string, error)
	URL(ctx context.Context) (string, error)
	// Eval evaluates a JS function expression and returns its decoded JSON
	// result. Promises are awaited.
	Eval(ctx context.Context, expression string) (any, error)
	Cookie(ctx context.Context) ([]Cookie, error)
	Close() error
	// Name identifies the driver in results ("rod" | "chromedp").
	Name() string
	// LaunchArgs returns the sanitized command line handed to the browser
	// (best effort, for the report's configuration checklist).
	LaunchArgs() []string
}

// NewDriver builds a driver by name. Supported: "rod", "chromedp".
func NewDriver(name string) (Driver, error) {
	switch name {
	case "rod":
		return &rodDriver{}, nil
	case "chromedp":
		return &chromedpDriver{}, nil
	default:
		return nil, &unknownDriverError{name: name}
	}
}

type unknownDriverError struct{ name string }

func (e *unknownDriverError) Error() string { return "unknown driver: " + e.name }
