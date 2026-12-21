package browser

import (
	"os"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestFindBrowser(t *testing.T) {
	b, err := FindBrowser()
	if err != nil {
		t.Fatalf("FindBrowser() failed: %v", err)
	}

	t.Logf("Found browser: %s at %s (portable: %v)", b.Name, b.Path, b.IsPortable)

	if _, err := os.Stat(b.Path); err != nil {
		t.Errorf("Detected browser path does not exist: %s", b.Path)
	}

	opts := DefaultExecAllocatorOptions(b.Path, true)
	if len(opts) == 0 {
		t.Errorf("Expected non-empty allocator options")
	}
}

func TestChromedpLaunch(t *testing.T) {
	session, err := NewSession(t.Context(), true)
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	defer session.Close()

	ctx, cancel := session.NewTab(15 * time.Second)
	defer cancel()

	if err := chromedp.Do(ctx, chromedp.Navigate("https://example.com")); err != nil {
		t.Fatalf("chromedp navigate failed: %v", err)
	}

	title, err := chromedp.Run(ctx, chromedp.Title())
	if err != nil {
		t.Fatalf("chromedp Title failed: %v", err)
	}

	t.Logf("Navigated successfully! Page title: %q", title)
	if title != "Example Domain" {
		t.Errorf("Expected title 'Example Domain', got %q", title)
	}
}

func TestMATSProfileDirAndClear(t *testing.T) {
	dir, err := MATSProfileDir()
	if err != nil {
		t.Fatalf("MATSProfileDir() failed: %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("expected profile dir to exist: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("expected profile path to be directory: %s", dir)
	}

	opts := ExecAllocatorOptions("/bin/true", true, dir)
	if len(opts) <= len(DefaultExecAllocatorOptions("/bin/true", true)) {
		t.Fatalf("expected ExecAllocatorOptions with userDataDir to include an extra option")
	}

	// Test ClearMATSProfile on an isolated temp directory (never touch user's real profile)
	tmpDir := t.TempDir()
	if err := ClearMATSProfile(tmpDir); err != nil {
		t.Fatalf("ClearMATSProfile failed: %v", err)
	}
	if _, err := os.Stat(tmpDir); !os.IsNotExist(err) {
		t.Fatalf("expected cleared temp profile dir to be removed")
	}
}

func TestFindFullBrowser(t *testing.T) {
	b, err := FindFullBrowser()
	if err != nil {
		t.Fatalf("FindFullBrowser() failed: %v", err)
	}
	if b.IsPortable {
		t.Fatalf("expected FindFullBrowser to exclude portable headless shell, got %s", b.Name)
	}
}
