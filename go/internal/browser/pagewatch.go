package browser

import (
	"context"

	"javsp-go/internal/sidecar"
)

// PageState is the compact rendered-page fact set returned by PageStateJS
// (_PAGE_STATE_JS parity). A nil *PageState means no live probe is available
// (fake drivers / eval failures) and the watch stays conservative.
type PageState struct {
	Ready       string
	URL         string
	Title       string
	Text        string
	Resources   int
	Interactive bool
	Controls    []string
	// TimeOrigin is performance.timeOrigin (document identity). A Cloudflare
	// challenge page that reloads itself produces a new TimeOrigin; such a
	// self-reload is not challenge progress.
	TimeOrigin float64
}

// PageStateJS is the ported _PAGE_STATE_JS, adapted to a JS function
// expression for rod Eval. Links and the Cloudflare footer are not a
// verification control; only a real checkbox/button/password/captcha frame is
// what a human can operate.
const PageStateJS = `() => {
  const view = document.defaultView;
  if (!view) return null;
  const visible = (el) => {
    if (!el || el.disabled || el.readOnly) return false;
    if (el.closest('[hidden],[inert],[aria-hidden="true"]')) return false;
    const style = view.getComputedStyle(el);
    if (!style || style.display === 'none' || style.visibility === 'hidden' || style.visibility === 'collapse'
        || parseFloat(style.opacity) === 0) return false;
    if (el.getClientRects().length === 0) return false;
    const rect = el.getBoundingClientRect();
    if (rect.width <= 1 || rect.height <= 1) return false;
    return rect.bottom > 0 && rect.right > 0 && rect.top < view.innerHeight && rect.left < view.innerWidth;
  };
  const controls = [];
  const selector = 'input:not([type="hidden"]),button,select,textarea,[role="button"],[role="checkbox"],.cf-turnstile,iframe';
  for (const el of document.querySelectorAll(selector)) {
    if (el.tagName === 'IFRAME') {
      const src = (el.src || '') + ' ' + (el.title || '');
      if (!/challenge|captcha|turnstile|verify/i.test(src)) continue;
    }
    if (visible(el)) controls.push(el.tagName.toLowerCase());
  }
  let text = '';
  try { text = ((document.body && document.body.innerText) || '').replace(/\s+/g, ' ').trim(); }
  catch (error) { text = ''; }
  let resources = 0;
  try { resources = view.performance.getEntriesByType('resource').length; } catch (error) { resources = 0; }
  let timeOrigin = 0;
  try { timeOrigin = Number(view.performance.timeOrigin || 0); } catch (error) { timeOrigin = 0; }
  return {
    ready: document.readyState,
    url: String(location.href || ''),
    title: String(document.title || ''),
    text: text.slice(0, 2000),
    resources: resources,
    interactive: controls.length > 0,
    controls: controls.slice(0, 8),
    time_origin: timeOrigin
  };
}`

// PasswordProbeJS is the ported _PASSWORD_PROBE_JS: True only when the
// rendered page shows an editable password field (layout, not markup; the
// saved HTML may contain a closed login modal, e.g. JavDB .modal display:none).
const PasswordProbeJS = `() => {
  const shown = (el, view) => {
    if (!el || el.disabled || el.readOnly) return false;
    if (el.closest('[hidden],[inert],[aria-hidden="true"]')) return false;
    const style = view.getComputedStyle(el);
    if (!style || style.display === 'none' || style.visibility === 'hidden' || style.visibility === 'collapse'
        || parseFloat(style.opacity) === 0) return false;
    if (el.getClientRects().length === 0) return false;
    const rect = el.getBoundingClientRect();
    if (rect.width <= 1 || rect.height <= 1) return false;
    if (rect.bottom <= 0 || rect.right <= 0 || rect.top >= view.innerHeight || rect.left >= view.innerWidth) return false;
    for (let node = el.parentElement; node; node = node.parentElement) {
      const parent = view.getComputedStyle(node);
      if (parseFloat(parent.opacity) === 0 || parent.contentVisibility === 'hidden') return false;
    }
    return true;
  };
  const walk = (doc) => {
    const view = doc.defaultView;
    if (!view) return false;
    for (const el of doc.querySelectorAll('input[type="password" i]')) {
      if (shown(el, view)) return true;
    }
    for (const frame of doc.querySelectorAll('iframe, frame')) {
      if (frame.getClientRects().length === 0) continue;
      const style = view.getComputedStyle(frame);
      if (style.display === 'none' || style.visibility === 'hidden' || style.visibility === 'collapse') continue;
      let inner = null;
      try { inner = frame.contentDocument; } catch (error) { inner = null; }
      if (inner && walk(inner)) return true;
    }
    return false;
  };
  return walk(document);
}`

// probePageState mirrors _page_state: compact rendered facts or nil when no
// live probe is available (eval error / non-dict result).
func probePageState(ctx context.Context, s Session) *PageState {
	value, err := s.Eval(ctx, PageStateJS)
	if err != nil {
		return nil
	}
	m, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	state := &PageState{
		Ready:       pyStr(m["ready"]),
		URL:         pyStr(m["url"]),
		Title:       pyStr(m["title"]),
		Text:        pyStr(m["text"]),
		Interactive: truthy(m["interactive"]),
	}
	if n, ok := toFloat(m["resources"]); ok {
		state.Resources = int(n)
	}
	if n, ok := toFloat(m["time_origin"]); ok {
		state.TimeOrigin = n
	}
	if controls, ok := m["controls"].([]any); ok {
		for _, c := range controls {
			state.Controls = append(state.Controls, pyStr(c))
		}
	}
	return state
}

// hasVisiblePassword mirrors has_visible_password; an eval error propagates so
// page_problem keeps waiting ('login') exactly like an unreadable DOM.
func hasVisiblePassword(ctx context.Context, s Session) (bool, error) {
	value, err := s.Eval(ctx, PasswordProbeJS)
	if err != nil {
		return false, err
	}
	return truthy(value), nil
}

// readyStateJS is the lightweight document.readyState probe used by the
// clean-page settle gate (195). It is a function expression for rod Eval.
const readyStateJS = `() => document.readyState`

// readReadyState returns document.readyState ("loading"/"interactive"/
// "complete") or "" when no live probe is available (fake drivers / eval
// failure). A map result (fake drivers that answer every probe with the
// PageState dict) is accepted via its "ready" field so the settle gate works
// against the scripted test sessions too.
func readReadyState(ctx context.Context, s Session) string {
	value, err := s.Eval(ctx, readyStateJS)
	if err != nil {
		return ""
	}
	if str, ok := value.(string); ok {
		return str
	}
	if m, ok := value.(map[string]any); ok {
		return pyStr(m["ready"])
	}
	return ""
}

// pageSignature is the progress signature (ready, title, text, resources,
// interactive); any change refreshes changedAt.
type pageSignature struct {
	ready       string
	title       string
	text        string
	resources   int
	interactive bool
}

// PageWatch ports _PageWatch: separate natural loading, required interaction
// and a stuck challenge. A challenge that keeps changing stays loading with no
// fixed cap (bounded only by the caller's deadline) so automatic solving never
// prompts the operator. Clock values are monotonic seconds (injected).
type PageWatch struct {
	Deadline       *float64
	challengeSince *float64
	emptySince     *float64
	signature      *pageSignature
	changedAt      *float64
	readErrorSince *float64
	document       float64 // first observed document identity of this challenge
}

// NewPageWatch builds a watch with an optional caller deadline.
func NewPageWatch(deadline *float64) *PageWatch { return &PageWatch{Deadline: deadline} }

// Reset restarts progress detection after the operator refreshes or extends.
// keepChallenge preserves challengeSince (extend keeps the challenge clock).
func (w *PageWatch) Reset(keepChallenge bool) {
	if !keepChallenge {
		w.challengeSince = nil
	}
	w.emptySince = nil
	w.signature = nil
	w.changedAt = nil
	w.readErrorSince = nil
	w.document = 0
}

// ReadFailed records a transient page-read failure; true once the failure has
// persisted for ReadFailureGrace (4s) and the session must end.
func (w *PageWatch) ReadFailed(now float64) bool {
	if w.readErrorSince == nil {
		w.readErrorSince = &now
	}
	return now-*w.readErrorSince >= sidecar.ReadFailureGrace
}

// ReadOK clears the transient read-failure clock.
func (w *PageWatch) ReadOK() { w.readErrorSince = nil }

// Observe returns "loading", "interactive", "manual", "stalled" or
// "empty-stalled" for the current problem/page-state pair (observe parity).
func (w *PageWatch) Observe(problem string, state *PageState, now float64) string {
	if state != nil {
		if state.TimeOrigin != 0 && w.document == 0 {
			w.document = state.TimeOrigin
		}
		reloaded := state.TimeOrigin != 0 && w.document != 0 && state.TimeOrigin != w.document
		sig := pageSignature{
			ready:       state.Ready,
			title:       state.Title,
			text:        state.Text,
			resources:   state.Resources,
			interactive: state.Interactive,
		}
		if w.signature == nil || sig != *w.signature {
			w.signature = &sig
			// A new document is the challenge page reloading itself, not
			// progress towards a solved challenge: keep changedAt so the
			// no-progress window still expires and the operator is prompted.
			if !reloaded {
				w.changedAt = &now
			}
		}
	}
	switch problem {
	case "login":
		w.challengeSince = nil
		w.emptySince = nil
		return "interactive"
	case "challenge":
		if w.challengeSince == nil {
			w.challengeSince = &now
		}
		if state == nil {
			// No live probe: do not declare it stalled.
			return "interactive"
		}
		if state.Interactive {
			return "interactive"
		}
		if state.Ready != "complete" && state.Ready != "interactive" {
			return "loading"
		}
		if w.Deadline != nil && now >= *w.Deadline {
			// Automatic budget spent -> operator fallback.
			return "manual"
		}
		progressing := (w.changedAt != nil && now-*w.changedAt < sidecar.ChallengeNoProgressWindow) ||
			now-*w.challengeSince < sidecar.ChallengeNoProgressWindow ||
			// A budget shorter than the no-progress window ends through the
			// caller's deadline/fallback instead of being classified stalled.
			(w.Deadline != nil && *w.Deadline-now < sidecar.ChallengeNoProgressWindow)
		if !progressing {
			return "stalled"
		}
		return "loading"
	}
	w.challengeSince = nil
	if problem == "empty" {
		if state != nil && state.Ready != "complete" && state.Ready != "interactive" {
			return "loading"
		}
		if w.emptySince == nil {
			w.emptySince = &now
		}
		if now-*w.emptySince >= sidecar.EmptyStallAfter {
			return "empty-stalled"
		}
		return "loading"
	}
	w.emptySince = nil
	// An unknown problem keeps the conservative wait.
	return "interactive"
}
