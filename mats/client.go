package mats

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/chromedp"
	"verification_studio/browser"
)

var (
	ErrRateLimited  = errors.New("rate limited by Cloudflare/gateway")
	ErrPageNotFound = errors.New("page returned HTTP 404 Not Found")
	ErrNoData       = errors.New("no verification data rendered for selected curves")
	ErrAuthRequired = errors.New("MATS authentication required (sign in via NOAA Entra ID or email OTP)")
)

// Client handles automated interaction with NOAA GSL MATS web applications.
type Client struct {
	session              *browser.Session
	logger               func(string)
	mu                   sync.Mutex
	consecutiveCooldowns int
}

// NewClient initializes a MATS automation client with a browser session.
func NewClient(session *browser.Session) *Client {
	return &Client{session: session}
}

// ResetCooldowns clears the consecutive cooldown counter upon a successful fetch.
func (c *Client) ResetCooldowns() {
	c.mu.Lock()
	c.consecutiveCooldowns = 0
	c.mu.Unlock()
}

// SetLogger configures an optional real-time logging sink for operational messages.
func (c *Client) SetLogger(fn func(string)) {
	c.logger = fn
}

// Log outputs a formatted operational message to the registered logger or standard output.
func (c *Client) Log(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if c.logger != nil {
		c.logger(msg)
	} else {
		fmt.Print(msg)
	}
}

// sleepContext pauses for d or returns early with ctx.Err() if the context is canceled.
func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// isCanceled returns true if the error or context indicates cancellation.
func isCanceled(ctx context.Context, err error) bool {
	return errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled))
}

// OpenMATSPage navigates to a MATS page and verifies the UI initializes cleanly.
// It fails fast if the page requires authentication, returns HTTP 404, hangs, or encounters a Cloudflare challenge.
func (c *Client) OpenMATSPage(ctx context.Context, pageURL string) error {
	if err := chromedp.Do(ctx, chromedp.Navigate(pageURL)); err != nil {
		if isCanceled(ctx, err) {
			return context.Canceled
		}
		if errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "deadline exceeded") {
			return fmt.Errorf("%w: failed to navigate to %s: %v", ErrRateLimited, SanitizeURLForLog(pageURL), err)
		}
		return fmt.Errorf("failed to navigate to %s: %w", SanitizeURLForLog(pageURL), err)
	}

	start := time.Now()
	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return context.Canceled
			}
			return fmt.Errorf("%w: page navigation or control loading timed out: %v", ErrRateLimited, ctx.Err())
		default:
		}

		status, err := chromedp.Run(ctx, chromedp.Evaluate[string](matsPageStateScript))
		if err == nil {
			switch status {
			case "ready":
				return nil
			case "auth_required":
				curURL, _ := chromedp.Run(ctx, chromedp.Evaluate[string](`window.location ? window.location.href : ""`))
				if sanitized := SanitizeURLForLog(curURL); sanitized != "" {
					return fmt.Errorf("%w (redirected to %s)", ErrAuthRequired, sanitized)
				}
				return ErrAuthRequired
			case "404":
				return ErrPageNotFound
			case "cloudflare":
				return ErrRateLimited
			}
		} else if isCanceled(ctx, err) {
			return context.Canceled
		}

		if time.Since(start) > 25*time.Second {
			return fmt.Errorf("%w: timed out waiting for MATS page controls to initialize", ErrRateLimited)
		}
		if err := sleepContext(ctx, 250*time.Millisecond); err != nil {
			if errors.Is(err, context.Canceled) {
				return context.Canceled
			}
			return fmt.Errorf("%w: page wait interrupted: %v", ErrRateLimited, err)
		}
	}
}

func isRateLimited(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, ErrAuthRequired) {
		return false
	}
	if errors.Is(err, ErrRateLimited) {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "rate limited") ||
		strings.Contains(s, "cloudflare") ||
		strings.Contains(s, "429") ||
		strings.Contains(s, "503") ||
		strings.Contains(s, "504") ||
		strings.Contains(s, "connection reset") ||
		strings.Contains(s, "connection refused") ||
		strings.Contains(s, "err_timed_out") ||
		strings.Contains(s, "err_connection_timed_out") ||
		strings.Contains(s, "err_connection_reset")
}

// CooldownAndRestart gracefully terminates the active browser session, sleeps for the specified duration
// while emitting real-time countdown notifications, and re-allocates a fresh browser session.
func (c *Client) CooldownAndRestart(ctx context.Context, duration time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	if c.consecutiveCooldowns >= 4 {
		c.mu.Unlock()
		c.Log("  [COOLDOWN NOTICE] Maximum consecutive rate limit cooldowns reached (%d). Skipping further pauses.\n", c.consecutiveCooldowns)
		return nil
	}
	c.consecutiveCooldowns++
	c.mu.Unlock()

	c.Log("\n[RATE LIMIT COOLDOWN] [!] Detected NOAA GSL traffic throttling / timeout. Cooling down for %v...\n", duration)
	_ = c.session.Close()

	totalSec := int(duration.Seconds())
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	start := time.Now()
	for {
		elapsed := int(time.Since(start).Seconds())
		remaining := totalSec - elapsed
		if remaining <= 0 {
			break
		}
		c.Log("  [COOLDOWN] Remaining cooldown time: %ds...\n", remaining)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	c.Log("  [COOLDOWN] [OK] Cooldown completed. Re-initializing fresh browser session...\n\n")
	return c.session.Restart(ctx)
}

// RetryFetch executes a fetch action with automatic retry and backoff on transient network or timeout failures.
// User cancellation (context.Canceled) aborts immediately without retrying or cooling down.
func (c *Client) RetryFetch(ctx context.Context, tag string, maxAttempts int, backoff time.Duration, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var err error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err = fn()
		if err == nil {
			c.ResetCooldowns()
			return nil
		}
		if isCanceled(ctx, err) {
			return context.Canceled
		}
		if errors.Is(err, ErrPageNotFound) || errors.Is(err, ErrNoData) || errors.Is(err, ErrAuthRequired) {
			// Permanent 404, confirmed empty dataset, or auth wall: abort immediately
			return err
		}
		if attempt < maxAttempts {
			if isRateLimited(err) {
				c.Log("  [RATE LIMIT] %s hit traffic throttling / timeout (%v). Entering 3-minute cooldown...\n", tag, err)
				if cdErr := c.CooldownAndRestart(ctx, 3*time.Minute); cdErr != nil {
					if isCanceled(ctx, cdErr) {
						return context.Canceled
					}
					c.Log("  [COOLDOWN ERROR] Failed to restart browser: %v\n", cdErr)
				}
			} else {
				c.Log("  [RETRY] %s encountered error (%v). Retrying in %v (attempt %d/%d)...\n", tag, err, backoff, attempt, maxAttempts)
				if sleepErr := sleepContext(ctx, backoff); sleepErr != nil {
					return sleepErr
				}
			}
		}
	}
	return err
}

// fetchChartWithModels runs a multi-model chart fetch and, when MATS returns ErrNoData
// for the combined multi-model query, probes each model individually so models with
// missing data in the requested period/lead are skipped while valid ones still plot.
func (c *Client) fetchChartWithModels(
	ctx context.Context,
	fn, outPath, warnPrefix string,
	models []Model,
	fetchFn func(active []Model, targetPath string) error,
) error {
	if err := sleepContext(ctx, 300*time.Millisecond); err != nil {
		return err
	}
	err := c.RetryFetch(ctx, fn, 2, 2*time.Second, func() error {
		return fetchFn(models, outPath)
	})
	if err == nil {
		return nil
	}
	_ = os.Remove(outPath)
	if isCanceled(ctx, err) {
		return context.Canceled
	}
	if errors.Is(err, ErrAuthRequired) {
		return err
	}
	if !errors.Is(err, ErrNoData) || len(models) <= 1 {
		c.Log("  [%s] Failed to fetch %s: %v. Slot left empty.\n", warnPrefix, fn, err)
		return nil
	}

	c.Log("  [%s] %s returned no data across %d models (%v). Probing individual models...\n", warnPrefix, fn, len(models), err)
	var kept []Model
	var probePaths []string
	cleanupProbes := func() {
		for _, p := range probePaths {
			_ = os.Remove(p)
		}
	}
	defer cleanupProbes()

	for i, m := range models {
		if err := ctx.Err(); err != nil {
			return err
		}
		tmpProbe := fmt.Sprintf("%s.probe.%d.%d", outPath, i, time.Now().UnixNano())
		probePaths = append(probePaths, tmpProbe)

		probeErr := c.RetryFetch(ctx, fmt.Sprintf("%s[%s]", fn, m.Name), 1, 0, func() error {
			return fetchFn([]Model{m}, tmpProbe)
		})
		if probeErr == nil && isFileValid(tmpProbe) {
			kept = append(kept, m)
			continue
		}
		_ = os.Remove(tmpProbe)
		if isCanceled(ctx, probeErr) {
			return context.Canceled
		}
		if errors.Is(probeErr, ErrAuthRequired) {
			return probeErr
		}
		c.Log("  [%s] Model %s (%s) has no data for %s; skipping.\n", warnPrefix, m.Name, m.ID, fn)
	}

	if len(kept) == 0 {
		c.Log("  [%s] No verification data available for any model on %s. Slot left empty.\n", warnPrefix, fn)
		return nil
	}
	if len(kept) == 1 {
		for i, m := range models {
			if m.ID == kept[0].ID {
				if err := os.Rename(probePaths[i], outPath); err == nil {
					c.Log("  [%s] Rendered %s with available model %s only.\n", warnPrefix, fn, kept[0].Name)
					return nil
				}
				break
			}
		}
	}

	cleanupProbes()
	matchedErr := c.RetryFetch(ctx, fn, 2, 2*time.Second, func() error {
		return fetchFn(kept, outPath)
	})
	if matchedErr == nil {
		return nil
	}
	_ = os.Remove(outPath)
	if isCanceled(ctx, matchedErr) {
		return context.Canceled
	}
	if errors.Is(matchedErr, ErrAuthRequired) {
		return matchedErr
	}
	c.Log("  [%s] Failed to fetch %s with remaining models (%d): %v. Slot left empty.\n", warnPrefix, fn, len(kept), matchedErr)
	return nil
}

func plotButtonSelector(matched bool) string {
	if matched {
		return "#plotMatched"
	}
	return "#plotUnmatched"
}

// plotAndExportStyledChart triggers MATS plotting (matched for Dieoff/Profile, unmatched for TimeSeries),
// waits for the Plotly canvas, and exports the PNG.
func (c *Client) plotAndExportStyledChart(tabCtx context.Context, outPath string, colorMap map[string]string, models []Model, width, height int, matched bool) error {
	btn := plotButtonSelector(matched)
	if err := chromedp.Do(tabCtx, chromedp.Click(btn)); err != nil {
		if isCanceled(tabCtx, err) {
			return context.Canceled
		}
		return fmt.Errorf("failed to click %s: %w", btn, err)
	}

	waitPlotScript := `(() => {
		const modal = document.querySelector('#infoModal.show .modal-body, #errorModal.show .modal-body');
		if (modal) {
			const txt = (modal.innerText || '').replace(/\s+/g, ' ').trim();
			if (txt) return 'modal:' + txt;
		}
		const plots = Array.from(document.querySelectorAll('.js-plotly-plot'));
		const gd = plots.find(el => el.offsetWidth > 200 && el.offsetHeight > 200);
		if (!gd || !gd.data || gd.data.length === 0) return 'loading';
		const hasPoints = gd.data.some(t => {
			if (!t || t.name === 'x = 0' || t.name === 'y = 0') return false;
			if (!Array.isArray(t.x) || t.x.length === 0) return false;
			if (!Array.isArray(t.y) || t.y.length === 0) return false;
			return t.x.some(v => v !== null && v !== undefined) && t.y.some(v => v !== null && v !== undefined);
		});
		return hasPoints ? 'ready' : 'empty';
	})()`

	start := time.Now()
	rendered := false
	emptyPolls := 0
	for time.Since(start) < 20*time.Second {
		state, err := chromedp.Run(tabCtx, chromedp.Evaluate[string](waitPlotScript))
		if err != nil && isCanceled(tabCtx, err) {
			return context.Canceled
		}
		if err == nil {
			if state == "ready" {
				rendered = true
				break
			}
			if strings.HasPrefix(state, "modal:") {
				return fmt.Errorf("%w: MATS reported %q", ErrNoData, strings.TrimPrefix(state, "modal:"))
			}
			if state == "empty" {
				emptyPolls++
				if emptyPolls >= 3 {
					return fmt.Errorf("%w: Plotly canvas rendered with no curve data points (x.length == 0)", ErrNoData)
				}
			} else {
				emptyPolls = 0
			}
		}
		if err := sleepContext(tabCtx, 500*time.Millisecond); err != nil {
			return err
		}
	}

	if !rendered {
		return fmt.Errorf("timed out waiting for Plotly canvas to render")
	}

	if err := sleepContext(tabCtx, 1500*time.Millisecond); err != nil {
		return err
	}
	return c.ExportStyledChart(tabCtx, outPath, colorMap, models, width, height)
}

// CheckAvailableModels navigates to a MATS page and verifies which models exist in the data-source dropdown
// and (when opts.Dates is provided) skips models whose MATS date coverage has no overlap with the requested window.
func (c *Client) CheckAvailableModels(ctx context.Context, pageURL string, models []Model, opts ...CheckOptions) ([]Model, error) {
	var valid []Model
	err := c.RetryFetch(ctx, pageURL+" precheck", 2, 2*time.Second, func() error {
		tabCtx, cancel := c.session.NewTab(60 * time.Second)
		defer cancel()

		var opt CheckOptions
		if len(opts) > 0 {
			opt = opts[0]
		}

		applyPageOpts := func() error {
			if err := c.OpenMATSPage(tabCtx, pageURL); err != nil {
				return err
			}
			if err := sleepContext(tabCtx, 1200*time.Millisecond); err != nil {
				return err
			}
			if opt.Database != "" {
				_ = chromedp.Do(tabCtx, chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`(() => {
					if (window.matsParamUtils) {
						matsParamUtils.setInputValueForParamAndTriggerChange('database', '%s');
					}
				})()`, strings.ReplaceAll(opt.Database, "'", "\\'"))))
				if err := sleepContext(tabCtx, 900*time.Millisecond); err != nil {
					return err
				}
			}
			if opt.Variable != "" {
				_ = chromedp.Do(tabCtx, chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`(() => {
					if (window.matsParamUtils) {
						matsParamUtils.setInputValueForParamAndTriggerChange('variable', '%s');
					}
				})()`, strings.ReplaceAll(opt.Variable, "'", "\\'"))))
				if err := sleepContext(tabCtx, 900*time.Millisecond); err != nil {
					return err
				}
			}
			return nil
		}

		if err := applyPageOpts(); err != nil {
			return err
		}

		script := `(() => {
			const sel = document.getElementById('data-source') || document.querySelector('select[name="data-source"]');
			if (!sel) return JSON.stringify({options: [], dates: null});
			const opts = Array.from(sel.options).map(o => o.value || o.text);
			let datesMap = null;
			try {
				const ds = window.matsParamUtils && matsParamUtils.getParameterForName('data-source');
				if (ds && ds.dates && typeof ds.dates === 'object') {
					datesMap = ds.dates;
				}
			} catch (e) {}
			return JSON.stringify({options: opts, dates: datesMap});
		})()`

		metaJSON, err := chromedp.Run(tabCtx, chromedp.Evaluate[string](script))
		if err != nil {
			return fmt.Errorf("failed to retrieve available models: %w", err)
		}

		var meta struct {
			Options []string `json:"options"`
			Dates   map[string]struct {
				MinDate string `json:"minDate"`
				MaxDate string `json:"maxDate"`
			} `json:"dates"`
		}
		if err := json.Unmarshal([]byte(metaJSON), &meta); err != nil {
			return fmt.Errorf("failed to parse available options: %w", err)
		}

		availMap := make(map[string]string)
		for _, a := range meta.Options {
			trimmed := strings.TrimSpace(a)
			if trimmed != "" {
				availMap[trimmed] = trimmed
			}
		}

		var candidates []Model
		for _, m := range models {
			if _, ok := availMap[m.ID]; ok {
				candidates = append(candidates, m)
			} else if _, ok := availMap[m.Name]; ok {
				candidates = append(candidates, m)
			} else {
				found := false
				for a := range availMap {
					if strings.EqualFold(a, m.ID) || strings.EqualFold(a, m.Name) {
						candidates = append(candidates, m)
						found = true
						break
					}
				}
				if !found {
					c.Log("  [NOTICE] Model %s (%s) not found in MATS database at %s. Skipping.\n", m.Name, m.ID, pageURL)
				}
			}
		}

		valid = nil
		reqStart, reqEnd, hasReqRange := parseMATSDateRange(opt.Dates)
		if !hasReqRange || len(candidates) == 0 {
			valid = candidates
			return nil
		}

		if len(meta.Dates) > 0 {
			for _, m := range candidates {
				if r, ok := meta.Dates[m.ID]; ok && r.MinDate != "" && r.MaxDate != "" {
					minT, errMin := parseMATSTimestamp(r.MinDate)
					maxT, errMax := parseMATSTimestamp(r.MaxDate)
					if errMin == nil && errMax == nil && (reqEnd.Before(minT) || reqStart.After(maxT)) {
						c.Log("  [NOTICE] Model %s (%s) has no data in [%s] (MATS range: %s - %s) at %s. Skipping.\n",
							m.Name, m.ID, opt.Dates, r.MinDate, r.MaxDate, pageURL)
						continue
					}
				}
				valid = append(valid, m)
			}
			return nil
		}

		// Pages like upperair/radar/ceil-vis do not pre-populate ds.dates; probe maxDate via data-source selection.
		needsReset := false
		for _, m := range candidates {
			if needsReset {
				if err := applyPageOpts(); err != nil {
					return err
				}
				needsReset = false
			}
			_ = chromedp.Do(tabCtx, chromedp.Evaluate[chromedp.Void](SetParamJS("data-source", m.ID)))
			if err := sleepContext(tabCtx, 700*time.Millisecond); err != nil {
				return err
			}
			curRange, evalErr := chromedp.Run(tabCtx, chromedp.Evaluate[string](`(() => {
				const el = document.getElementById('curve-dates-dateRange') || document.getElementById('dates-dateRange');
				return el ? el.value : '';
			})()`))
			if evalErr == nil {
				if _, maxT, ok := parseMATSDateRange(curRange); ok && reqStart.After(maxT) {
					c.Log("  [NOTICE] Model %s (%s) has no data in [%s] (MATS latest window: %s) at %s. Skipping.\n",
						m.Name, m.ID, opt.Dates, curRange, pageURL)
					needsReset = true
					continue
				}
			}
			valid = append(valid, m)
		}

		return nil
	})

	if err != nil {
		return nil, err
	}
	return valid, nil
}

// ExportStyledChart applies uniform NOAA GSL line styles and exports the canvas directly to a PNG file.
func (c *Client) ExportStyledChart(ctx context.Context, outPath string, colorMap map[string]string, models []Model, width, height int) error {
	meta := map[string]any{
		"colorMap": colorMap,
		"models":   models,
	}
	metaBytes, _ := json.Marshal(meta)

	restyleScript := fmt.Sprintf(`(() => {
		const meta = %s;
		const colorMap = meta.colorMap || {};
		const models = meta.models || [];
		const plots = Array.from(document.querySelectorAll('.js-plotly-plot'));
		const gd = plots.find(el => el.offsetWidth > 200 && el.offsetHeight > 200);
		if (!gd || !gd.data) return false;

		const hasMainMetric = gd.data.some(t => {
			const n = (t.name || "").toLowerCase();
			return !n.includes("bias") && n !== "x = 0" && n !== "y = 0";
		});

		gd.data.forEach((trace) => {
			if (!trace.name || trace.name === "x = 0" || trace.name === "y = 0") return;

			// Extract exact data-source identifier from MATS trace name (e.g. "Curve0: <data-source> at <region>...")
			let rawSource = trace.name;
			const colonIdx = rawSource.indexOf(":");
			if (colonIdx !== -1) {
				rawSource = rawSource.substring(colonIdx + 1).trim();
			}
			const atIdx = rawSource.indexOf(" at ");
			if (atIdx !== -1) {
				rawSource = rawSource.substring(0, atIdx).trim();
			} else {
				const commaIdx = rawSource.indexOf(",");
				if (commaIdx !== -1) {
					rawSource = rawSource.substring(0, commaIdx).trim();
				}
			}

			// 1. Strict equality matching first against model ID or custom Name
			let matchedModel = models.find(m => m.id === rawSource || m.name === rawSource);

			// 2. Token boundary match fallback (word boundary instead of arbitrary substring)
			if (!matchedModel) {
				matchedModel = models.find(m => {
					const escaped = m.id.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
					const re = new RegExp("(^|[:\\s])" + escaped + "(\\s+at\\s+|[\\s,]|$)");
					return re.test(trace.name);
				});
			}

			let matchedColor = matchedModel ? matchedModel.color : null;
			if (!matchedColor) {
				for (const [key, color] of Object.entries(colorMap)) {
					if (key === rawSource) {
						matchedColor = color;
						break;
					}
				}
			}

			const isBias = trace.name.toLowerCase().includes("bias");
			const color = matchedColor || (trace.line && trace.line.color) || "#1d4ed8";
			const shortName = matchedModel ? matchedModel.name : rawSource;

			if (trace.line) {
				trace.line.color = color;
				trace.line.dash = isBias ? "dash" : "solid";
				trace.line.width = 4.5;
			}
			if (trace.marker) {
				trace.marker.color = color;
				trace.marker.size = Math.max(trace.marker.size || 6, 8);
			}
			if (trace.error_y) {
				trace.error_y.color = color;
				trace.error_y.thickness = 2.5;
			}
			if (trace.error_x) {
				trace.error_x.color = color;
				trace.error_x.thickness = 2.5;
			}

			trace.name = shortName;
			trace.showlegend = false;
		});

		if (gd.layout) {
			// Clear chart title to maximize vertical plotting area
			gd.layout.title = { text: '' };
			if (gd.layout.titlefont) gd.layout.titlefont = { size: 0 };

			// Hide internal legend box to eliminate overlap (slide sidebar provides full legend)
			gd.layout.showlegend = false;
			if (gd.layout.legend) {
				delete gd.layout.legend;
			}

			// Compact top margin to grant extra vertical space for the curves
			if (!gd.layout.margin) gd.layout.margin = {};
			gd.layout.margin.t = 25;

			// Enlarge all axes titles & tick fonts across all subplots, subdomains, and secondary axes
			Object.keys(gd.layout).filter(k => /^[xy]axis\d*$/.test(k)).forEach(ax => {
				if (gd.layout[ax]) {
					gd.layout[ax].automargin = true;
					if (gd.layout[ax].title) {
						if (typeof gd.layout[ax].title === 'string') {
							gd.layout[ax].titlefont = Object.assign({}, gd.layout[ax].titlefont, { size: 34, color: '#0f172a' });
							gd.layout[ax].title = { text: gd.layout[ax].title, font: { size: 34, color: '#0f172a' } };
						} else {
							gd.layout[ax].title.font = Object.assign({}, gd.layout[ax].title.font, { size: 34, color: '#0f172a' });
						}
					} else if (gd.layout[ax].titlefont) {
						gd.layout[ax].titlefont.size = 34;
					}
					if (gd.layout[ax].tickfont) {
						gd.layout[ax].tickfont.size = 28;
						gd.layout[ax].tickfont.color = '#0f172a';
					} else {
						gd.layout[ax].tickfont = { size: 28, color: '#0f172a' };
					}
				}
			});
		}

		Plotly.redraw(gd);
		return true;
	})()`, string(metaBytes))

	_, err := chromedp.Run(ctx, chromedp.Evaluate[bool](restyleScript))
	if err != nil {
		if isCanceled(ctx, err) {
			return context.Canceled
		}
		return fmt.Errorf("failed to restyle Plotly chart: %w", err)
	}

	if err := sleepContext(ctx, 800*time.Millisecond); err != nil {
		return err
	}

	exportScript := fmt.Sprintf(`(async () => {
		const plots = Array.from(document.querySelectorAll('.js-plotly-plot'));
		const gd = plots.find(el => el.offsetWidth > 200 && el.offsetHeight > 200);
		if (window.Plotly && gd) {
			return await Plotly.toImage(gd, {
				format: 'png',
				width: %d,
				height: %d
			});
		}
		return "";
	})()`, width, height)

	imgData, err := chromedp.Run(ctx, chromedp.Evaluate[string](exportScript, chromedp.EvalAwaitPromise))
	if err != nil {
		if isCanceled(ctx, err) {
			return context.Canceled
		}
		return fmt.Errorf("failed to export Plotly canvas: %w", err)
	}

	if !strings.HasPrefix(imgData, "data:image/png;base64,") {
		return fmt.Errorf("invalid image data returned from Plotly.toImage: length=%d", len(imgData))
	}

	rawB64 := strings.TrimPrefix(imgData, "data:image/png;base64,")
	data, err := base64.StdEncoding.DecodeString(rawB64)
	if err != nil {
		return fmt.Errorf("failed to decode base64 PNG data: %w", err)
	}

	// Atomic file write
	dir := filepath.Dir(outPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmpFile := fmt.Sprintf("%s.tmp.%d", outPath, time.Now().UnixNano())
	if err := os.WriteFile(tmpFile, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmpFile, outPath)
}

// SetParamJS generates a JavaScript expression to set a MATS input parameter and trigger reactivity.
func SetParamJS(key, value string) string {
	escapedVal := strings.ReplaceAll(value, "'", "\\'")
	return fmt.Sprintf("matsParamUtils.setInputValueForParamAndTriggerChange('%s', '%s');", key, escapedVal)
}

// SetDateRangeJS generates JavaScript that updates both the MATS parameter value and its daterangepicker widget.
func SetDateRangeJS(paramName, dateRange string) string {
	escapedParam := strings.ReplaceAll(paramName, "'", "\\'")
	escapedVal := strings.ReplaceAll(dateRange, "'", "\\'")
	return fmt.Sprintf(`(() => {
		const elem = matsParamUtils.getInputElementForParamName ? matsParamUtils.getInputElementForParamName('%s') : null;
		const drp = elem && window.$ ? $(elem).data('daterangepicker') : null;
		const parts = '%s'.split(' - ');
		if (drp && parts.length === 2) {
			drp.setStartDate(parts[0].trim());
			drp.setEndDate(parts[1].trim());
		}
		matsParamUtils.setInputValueForParamAndTriggerChange('%s', '%s');
		if (drp && elem && window.$) {
			$(elem).val('%s').trigger('apply.daterangepicker', drp).trigger('change');
		}
	})();`, escapedParam, escapedVal, escapedParam, escapedVal, escapedVal)
}

// SetTimeSeriesDates applies the global TimeSeries `dates` parameter after any async data-source callbacks settle.
func (c *Client) SetTimeSeriesDates(tabCtx context.Context, dates string) error {
	if strings.TrimSpace(dates) == "" {
		return nil
	}
	if err := sleepContext(tabCtx, 350*time.Millisecond); err != nil {
		return err
	}
	if err := chromedp.Do(tabCtx, chromedp.Evaluate[chromedp.Void](SetDateRangeJS("dates", dates))); err != nil {
		return err
	}
	return sleepContext(tabCtx, 150*time.Millisecond)
}

func parseMATSTimestamp(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	for _, layout := range []string{"01/02/2006 15:04", "01/02/2006"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized MATS timestamp %q", raw)
}

func parseMATSDateRange(dateRange string) (time.Time, time.Time, bool) {
	parts := strings.Split(strings.TrimSpace(dateRange), " - ")
	if len(parts) != 2 {
		return time.Time{}, time.Time{}, false
	}
	start, errStart := parseMATSTimestamp(parts[0])
	end, errEnd := parseMATSTimestamp(parts[1])
	if errStart != nil || errEnd != nil {
		return time.Time{}, time.Time{}, false
	}
	return start, end, true
}
