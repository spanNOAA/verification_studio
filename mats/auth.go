package mats

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
	"verification_studio/browser"
)

// DefaultMATSAuthURL is the canonical MATS endpoint used to verify or initiate login.
const DefaultMATSAuthURL = "https://gsl.noaa.gov/mats/surface"

// DefaultLoginTimeout bounds how long interactive browser sign-in waits for MFA/OTP completion.
const DefaultLoginTimeout = 5 * time.Minute

var authURLHosts = []string{
	"cloudflareaccess.com",
	"login.microsoftonline.com",
	"login.microsoft.com",
	"login.live.com",
	"microsoftonline.com",
	"sso.noaa.gov",
	"auth.noaa.gov",
	"accounts.noaa.gov",
}

var authURLPathFragments = []string{
	"/cdn-cgi/access/",
	"/oauth2/",
	"/saml",
	"/login",
	"/signin",
	"/sign-in",
}

// SanitizeURLForLog strips query parameters and fragments so auth codes/tokens are never logged.
func SanitizeURLForLog(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		if idx := strings.IndexAny(rawURL, "?#"); idx >= 0 {
			return rawURL[:idx]
		}
		return rawURL
	}
	u.RawQuery = ""
	u.Fragment = ""
	u.User = nil
	return u.String()
}

// IsAuthURL reports whether the given URL looks like a Cloudflare Access, Entra ID, or SSO login endpoint.
func IsAuthURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	path := strings.ToLower(u.Path)

	for _, h := range authURLHosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	for _, frag := range authURLPathFragments {
		if strings.Contains(path, frag) {
			return true
		}
	}
	return false
}

// IsMATSHostURL reports whether rawURL points to a NOAA GSL MATS page (not an external IdP).
func IsMATSHostURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	path := strings.ToLower(u.Path)
	return (host == "gsl.noaa.gov" || strings.HasSuffix(host, ".gsl.noaa.gov")) &&
		strings.HasPrefix(path, "/mats") &&
		!IsAuthURL(rawURL)
}

// matsPageStateScript inspects the current page and returns one of:
// "ready", "auth_required", "404", "cloudflare", or "loading".
const matsPageStateScript = `(() => {
	if (document.querySelector("#plotTypes-selector")) {
		return "ready";
	}
	const href = (window.location && window.location.href ? window.location.href : "").toLowerCase();
	const host = (window.location && window.location.hostname ? window.location.hostname : "").toLowerCase();
	const path = (window.location && window.location.pathname ? window.location.pathname : "").toLowerCase();
	const title = ((document.title || "") + "").toLowerCase();
	const bodyText = ((document.body ? document.body.innerText : "") || "").toLowerCase();

	if (bodyText.includes("404 page not found") || title.includes("404 not found") || bodyText.includes("404 not found")) {
		return "404";
	}

	const authHosts = [
		"cloudflareaccess.com",
		"login.microsoftonline.com",
		"login.microsoft.com",
		"login.live.com",
		"microsoftonline.com",
		"sso.noaa.gov",
		"auth.noaa.gov",
		"accounts.noaa.gov"
	];
	if (authHosts.some(h => host === h || host.endsWith("." + h))) {
		return "auth_required";
	}
	if (path.includes("/cdn-cgi/access/") || path.includes("/oauth2/") || path.includes("/saml") || path.includes("/login") || path.includes("/signin")) {
		return "auth_required";
	}

	const authTextHints = [
		"cloudflare access",
		"sign in to your account",
		"one-time pin",
		"one time pin",
		"enter your email",
		"send me a code",
		"email verification code",
		"entra id",
		"azure ad",
		"noaa entraid",
		"single sign-on",
		"verify your email"
	];
	if (authTextHints.some(h => title.includes(h) || bodyText.includes(h))) {
		return "auth_required";
	}

	const hasEmailInput = !!document.querySelector('input[type="email"], input[name*="email" i], input[name*="code" i], input[name*="pin" i]');
	const hasSubmitBtn = !!document.querySelector('button[type="submit"], input[type="submit"]');
	if (hasEmailInput && hasSubmitBtn) {
		return "auth_required";
	}

	if (
		title.includes("just a moment...") ||
		title.includes("attention required!") ||
		bodyText.includes("checking your browser") ||
		bodyText.includes("verify you are human") ||
		(bodyText.includes("cloudflare") && !href.includes("/cdn-cgi/access/"))
	) {
		return "cloudflare";
	}

	return "loading";
})()`

// CheckAuthStatus probes MATS using the client's active browser session and reports
// whether the session is currently authenticated.
func (c *Client) CheckAuthStatus(ctx context.Context) (bool, string, error) {
	tabCtx, cancel := c.session.NewTab(35 * time.Second)
	defer cancel()

	// Derive a combined context if caller passed a cancellable context
	if ctx != nil && ctx.Done() != nil {
		var stop func() bool
		stop = context.AfterFunc(ctx, cancel)
		defer stop()
	}

	err := c.OpenMATSPage(tabCtx, DefaultMATSAuthURL)
	if err == nil {
		return true, "Signed in to MATS", nil
	}
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return false, "Check canceled", context.Canceled
	}
	if errors.Is(err, ErrAuthRequired) {
		return false, "MATS login required (NOAA Entra ID or Email OTP)", ErrAuthRequired
	}
	if errors.Is(err, ErrRateLimited) {
		return false, "Blocked by Cloudflare security check or network timeout", ErrRateLimited
	}
	return false, err.Error(), err
}

// CheckStoredAuthStatus opens a temporary Chromium session backed by the dedicated MATS profile
// to verify whether valid authentication cookies are currently stored.
func CheckStoredAuthStatus(ctx context.Context, headless bool, profileDir string) (bool, string, error) {
	if strings.TrimSpace(profileDir) == "" {
		dir, err := browser.MATSProfileDir()
		if err != nil {
			return false, err.Error(), err
		}
		profileDir = dir
	}

	sess, err := browser.NewSessionWithOptions(ctx, browser.SessionOptions{
		Headless:    headless,
		UserDataDir: profileDir,
	})
	if err != nil {
		return false, err.Error(), err
	}
	defer sess.Close()

	client := NewClient(sess)
	return client.CheckAuthStatus(ctx)
}

// InteractiveLogin launches a visible Chromium window backed by the dedicated MATS profile
// so the user can sign in legitimately via NOAA Entra ID or Email OTP.
// It waits until the MATS interface (#plotTypes-selector) loads, flushes cookies, and closes cleanly.
func InteractiveLogin(ctx context.Context, targetURL string, profileDir string, onStatus func(string)) error {
	logStatus := func(msg string) {
		if onStatus != nil {
			onStatus(msg)
		}
	}

	if strings.TrimSpace(targetURL) == "" {
		targetURL = DefaultMATSAuthURL
	}
	if strings.TrimSpace(profileDir) == "" {
		dir, err := browser.MATSProfileDir()
		if err != nil {
			return err
		}
		profileDir = dir
	}

	fullBrowser, err := browser.FindFullBrowser()
	if err != nil {
		return err
	}

	if ctx == nil {
		ctx = context.Background()
	}
	loginCtx, cancelLogin := context.WithTimeout(ctx, DefaultLoginTimeout)
	defer cancelLogin()

	logStatus(fmt.Sprintf("Opening %s for MATS sign-in (profile: %s)...", fullBrowser.Name, profileDir))
	sess, err := browser.NewSessionWithOptions(loginCtx, browser.SessionOptions{
		Headless:    false,
		UserDataDir: profileDir,
		BrowserInfo: fullBrowser,
	})
	if err != nil {
		return fmt.Errorf("failed to open visible browser for MATS login: %w", err)
	}
	defer sess.Close()

	tabCtx, tabCancel := sess.NewTab(0)
	defer tabCancel()

	if err := chromedp.Do(tabCtx, chromedp.Navigate(targetURL)); err != nil {
		if errors.Is(loginCtx.Err(), context.Canceled) {
			return context.Canceled
		}
		return fmt.Errorf("failed to open MATS login page %s: %w", SanitizeURLForLog(targetURL), err)
	}

	logStatus("Complete sign-in in the browser window (NOAA Entra ID or Email OTP). Waiting for MATS to load...")

	lastReportedHost := ""
	for {
		select {
		case <-loginCtx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return context.Canceled
			}
			return fmt.Errorf("MATS sign-in timed out after %v", DefaultLoginTimeout)
		default:
		}

		// Inspect current URL and DOM state on the login tab
		curURL, urlErr := chromedp.Run(tabCtx, chromedp.Evaluate[string](`window.location ? window.location.href : ""`))
		if urlErr != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				return context.Canceled
			}
			low := strings.ToLower(urlErr.Error())
			if strings.Contains(low, "target closed") || strings.Contains(low, "no such target") || strings.Contains(low, "session closed") || strings.Contains(low, "browser has been closed") {
				return fmt.Errorf("browser window was closed before MATS sign-in completed")
			}
		} else {
			sanitized := SanitizeURLForLog(curURL)
			if u, parseErr := url.Parse(sanitized); parseErr == nil && u.Hostname() != "" && u.Hostname() != lastReportedHost {
				lastReportedHost = u.Hostname()
				logStatus(fmt.Sprintf("Active browser host: %s", lastReportedHost))
			}

			state, stateErr := chromedp.Run(tabCtx, chromedp.Evaluate[string](matsPageStateScript))
			if stateErr == nil && state == "ready" && IsMATSHostURL(curURL) {
				logStatus("MATS sign-in detected! Saving session cookies...")
				// Give Chromium a moment to flush updated cookies to disk before closing.
				if err := sleepContext(loginCtx, 1500*time.Millisecond); err != nil {
					return err
				}
				return nil
			}
		}

		if err := sleepContext(loginCtx, 750*time.Millisecond); err != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				return context.Canceled
			}
			return fmt.Errorf("MATS sign-in timed out after %v", DefaultLoginTimeout)
		}
	}
}
