package browser

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/storage"
	"github.com/chromedp/chromedp"
)

// SessionOptions configures a Chromium browser session.
type SessionOptions struct {
	Headless    bool
	UserDataDir string
	BrowserInfo *BrowserInfo
}

// Session manages the Chromium browser allocator and context lifecycle.
type Session struct {
	mu            sync.Mutex
	Info          *BrowserInfo
	parentCtx     context.Context
	headless      bool
	userDataDir   string
	allocCtx      context.Context
	cancelAlloc   context.CancelFunc
	browserCtx    context.Context
	cancelBrowser context.CancelFunc
	cookieCache   []*network.CookieParam
	closed        bool
}

// NewSession discovers the best host Chromium browser and initializes the allocator session.
func NewSession(parentCtx context.Context, headless bool) (*Session, error) {
	return NewSessionWithOptions(parentCtx, SessionOptions{Headless: headless})
}

// NewSessionWithOptions initializes a Chromium browser session with explicit profile and mode settings.
func NewSessionWithOptions(parentCtx context.Context, sOpts SessionOptions) (*Session, error) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	info := sOpts.BrowserInfo
	if info == nil {
		var err error
		info, err = FindBrowser()
		if err != nil {
			return nil, fmt.Errorf("failed to discover browser: %w", err)
		}
	}

	opts := ExecAllocatorOptions(info.Path, sOpts.Headless, sOpts.UserDataDir)
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(parentCtx, opts...)

	browserCtx, cancelBrowser := chromedp.NewContext(allocCtx)

	// Trigger initial browser startup
	if err := chromedp.Do(browserCtx); err != nil {
		cancelBrowser()
		cancelAlloc()
		return nil, fmt.Errorf("failed to initialize browser instance (%s): %w", info.Name, err)
	}

	return &Session{
		Info:          info,
		parentCtx:     parentCtx,
		headless:      sOpts.Headless,
		userDataDir:   sOpts.UserDataDir,
		allocCtx:      allocCtx,
		cancelAlloc:   cancelAlloc,
		browserCtx:    browserCtx,
		cancelBrowser: cancelBrowser,
	}, nil
}

// Path returns the absolute executable path of the running browser.
func (s *Session) Path() string {
	if s.Info != nil {
		return s.Info.Path
	}
	return ""
}

// Headless reports whether this session launches in headless mode.
func (s *Session) Headless() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.headless
}

// UserDataDir returns the persistent Chromium profile directory used by this session, if any.
func (s *Session) UserDataDir() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.userDataDir
}

// BrowserContext returns the underlying browser context (used to inspect targets across tabs).
func (s *Session) BrowserContext() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.browserCtx
}

// NewTab creates an isolated browser tab context derived from the active browser session.
func (s *Session) NewTab(timeout time.Duration) (context.Context, context.CancelFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tabCtx, cancelTab := chromedp.NewContext(s.browserCtx)
	if timeout > 0 {
		tabCtx, cancelTimeout := context.WithTimeout(tabCtx, timeout)
		return tabCtx, func() {
			cancelTimeout()
			cancelTab()
		}
	}
	return tabCtx, cancelTab
}

func cookiesToParams(cookies []*network.Cookie) []*network.CookieParam {
	params := make([]*network.CookieParam, 0, len(cookies))
	for _, c := range cookies {
		if c == nil || c.Name == "" || c.Domain == "" || c.PartitionKeyOpaque {
			continue
		}
		p := &network.CookieParam{
			Name:         c.Name,
			Value:        c.Value,
			Domain:       c.Domain,
			Path:         c.Path,
			Secure:       c.Secure,
			HTTPOnly:     c.HTTPOnly,
			SameSite:     c.SameSite,
			Priority:     c.Priority,
			SourceScheme: c.SourceScheme,
			SourcePort:   c.SourcePort,
			PartitionKey: c.PartitionKey,
		}
		if !c.Session && c.Expires > 0 {
			p.Expires = cdp.TimeSinceEpoch(c.Expires)
		}
		params = append(params, p)
	}
	return params
}

func (s *Session) captureCookiesLocked() {
	if s.browserCtx == nil || s.closed {
		return
	}
	capCtx, cancel := context.WithTimeout(s.browserCtx, 4*time.Second)
	defer cancel()
	cookies, err := chromedp.Run(capCtx, func(ctx context.Context, t *chromedp.Target) ([]*network.Cookie, error) {
		res, err := cdp.Call(ctx, t, storage.GetCookies, storage.GetCookiesParams{})
		if err != nil {
			return nil, err
		}
		return res.Cookies, nil
	})
	if err == nil && len(cookies) > 0 {
		s.cookieCache = cookiesToParams(cookies)
	}
}

func (s *Session) restoreCookiesLocked() {
	if len(s.cookieCache) == 0 || s.browserCtx == nil {
		return
	}
	resCtx, cancel := context.WithTimeout(s.browserCtx, 5*time.Second)
	defer cancel()
	err := chromedp.Do(resCtx, func(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) {
		_, err := cdp.Call(ctx, t, storage.SetCookies, storage.SetCookiesParams{Cookies: s.cookieCache})
		return chromedp.Void{}, err
	})
	if err == nil {
		return
	}
	// Fallback: apply cookies individually so one rejected cookie does not drop valid session cookies.
	for _, p := range s.cookieCache {
		_ = chromedp.Do(resCtx, func(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) {
			_, e := cdp.Call(ctx, t, storage.SetCookies, storage.SetCookiesParams{Cookies: []*network.CookieParam{p}})
			return chromedp.Void{}, e
		})
	}
}

// Close gracefully terminates all tabs and shuts down the browser process.
// It snapshots cookies in memory first so a subsequent Restart can preserve session-only cookies.
func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return nil
	}
	s.captureCookiesLocked()
	s.closed = true

	if s.cancelBrowser != nil {
		s.cancelBrowser()
	}
	if s.cancelAlloc != nil {
		s.cancelAlloc()
	}
	return nil
}

// Restart cleanly terminates the existing browser process and allocates a fresh browser session,
// preserving both the persistent profile directory and any in-memory session-only cookies.
func (s *Session) Restart(parentCtx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.closed {
		s.captureCookiesLocked()
	}

	if s.cancelBrowser != nil {
		s.cancelBrowser()
	}
	if s.cancelAlloc != nil {
		s.cancelAlloc()
	}

	if parentCtx == nil {
		parentCtx = s.parentCtx
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}

	opts := ExecAllocatorOptions(s.Info.Path, s.headless, s.userDataDir)
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(parentCtx, opts...)
	browserCtx, cancelBrowser := chromedp.NewContext(allocCtx)

	if err := chromedp.Do(browserCtx); err != nil {
		cancelBrowser()
		cancelAlloc()
		return fmt.Errorf("failed to re-initialize browser session: %w", err)
	}

	s.allocCtx = allocCtx
	s.cancelAlloc = cancelAlloc
	s.browserCtx = browserCtx
	s.cancelBrowser = cancelBrowser
	s.closed = false

	s.restoreCookiesLocked()
	return nil
}
