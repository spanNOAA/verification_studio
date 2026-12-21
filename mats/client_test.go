package mats

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIsRateLimited(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		// 1. Business & Plotly rendering timeouts (must NOT be treated as rate limits)
		{
			name:     "Plotly canvas render timeout",
			err:      fmt.Errorf("timed out waiting for Plotly canvas to render"),
			expected: false,
		},
		{
			name:     "Generic element waiting timeout",
			err:      fmt.Errorf("timeout waiting for selector #plot-done"),
			expected: false,
		},

		// 2. Genuine rate limiting and gateway errors (MUST be treated as rate limits)
		{
			name:     "Explicit ErrRateLimited",
			err:      ErrRateLimited,
			expected: true,
		},
		{
			name:     "Wrapped ErrRateLimited",
			err:      fmt.Errorf("fetch error: %w", ErrRateLimited),
			expected: true,
		},
		{
			name:     "HTTP 429 message",
			err:      errors.New("HTTP 429 Too Many Requests"),
			expected: true,
		},
		{
			name:     "HTTP 503 Service Unavailable",
			err:      errors.New("503 Service Temporarily Unavailable"),
			expected: true,
		},
		{
			name:     "HTTP 504 Gateway Timeout",
			err:      errors.New("504 Gateway Time-out"),
			expected: true,
		},
		{
			name:     "Cloudflare challenge",
			err:      errors.New("cloudflare challenge detected"),
			expected: true,
		},
		{
			name:     "Chrome connection timeout",
			err:      errors.New("net::ERR_CONNECTION_TIMED_OUT"),
			expected: true,
		},
		{
			name:     "Chrome err timed out",
			err:      errors.New("net::ERR_TIMED_OUT"),
			expected: true,
		},
		{
			name:     "Connection reset by peer",
			err:      errors.New("read: connection reset by peer"),
			expected: true,
		},
		{
			name:     "Connection refused",
			err:      errors.New("dial tcp: connection refused"),
			expected: true,
		},
		{
			name:     "Explicit context canceled",
			err:      context.Canceled,
			expected: false,
		},
		{
			name:     "Wrapped context canceled with ErrRateLimited",
			err:      fmt.Errorf("%w: %w", ErrRateLimited, context.Canceled),
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isRateLimited(tt.err)
			if got != tt.expected {
				t.Errorf("isRateLimited(%v) = %v, expected %v", tt.err, got, tt.expected)
			}
		})
	}
}

func TestResolveLeadHours(t *testing.T) {
	// 1. Nil configured leads should fall back to defaults
	resNil := ResolveLeadHours(nil, DefaultSurfaceLeads)
	if len(resNil) != len(DefaultSurfaceLeads) {
		t.Errorf("Expected fallback to defaults when nil, got %v", resNil)
	}

	// 2. Explicitly empty leads slice should remain empty (skipped component)
	resEmpty := ResolveLeadHours([]string{}, DefaultSurfaceLeads)
	if len(resEmpty) != 0 {
		t.Errorf("Expected empty slice when configured as empty, got %v", resEmpty)
	}

	// 3. Configured leads should be sorted and deduplicated
	resCustom := ResolveLeadHours([]string{"24h", "3", "1h", "3h"}, DefaultSurfaceLeads)
	expected := []string{"1", "3", "24"}
	if len(resCustom) != len(expected) {
		t.Fatalf("Expected %v, got %v", expected, resCustom)
	}
	for i := range expected {
		if resCustom[i] != expected[i] {
			t.Errorf("Index %d: expected %s, got %s", i, expected[i], resCustom[i])
		}
	}
}

func TestBuildConfigsEmptyLeads(t *testing.T) {
	sfcConfigs := BuildSurfaceTSConfigs([]string{})
	if len(sfcConfigs) != 0 {
		t.Errorf("Expected 0 configs for empty surface leads, got %d", len(sfcConfigs))
	}

	uaConfigs := BuildUAProfileConfigs([]string{})
	if len(uaConfigs) != 0 {
		t.Errorf("Expected 0 configs for empty UA leads, got %d", len(uaConfigs))
	}
}

func TestRetryFetchAbortsImmediatelyOnCancel(t *testing.T) {
	c := NewClient(nil)
	c.SetLogger(func(string) {})

	ctx, cancel := context.WithCancel(context.Background())
	attempts := 0

	start := time.Now()
	err := c.RetryFetch(ctx, "cancel-test", 5, 10*time.Second, func() error {
		attempts++
		cancel()
		return fmt.Errorf("%w: canceled during wait", ErrRateLimited)
	})
	elapsed := time.Since(start)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if attempts != 1 {
		t.Fatalf("expected exactly 1 attempt before immediate abort, got %d", attempts)
	}
	if elapsed > 250*time.Millisecond {
		t.Fatalf("RetryFetch took too long (%v) instead of aborting immediately", elapsed)
	}
}

func TestCooldownAndRestartCanceled(t *testing.T) {
	c := NewClient(nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	start := time.Now()
	err := c.CooldownAndRestart(ctx, 3*time.Minute)
	elapsed := time.Since(start)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if elapsed > 100*time.Millisecond {
		t.Fatalf("CooldownAndRestart took too long (%v) on canceled context", elapsed)
	}
}

func TestRetryFetchAbortsImmediatelyOnErrNoData(t *testing.T) {
	c := NewClient(nil)
	c.SetLogger(func(string) {})

	attempts := 0
	err := c.RetryFetch(context.Background(), "nodata-test", 3, time.Second, func() error {
		attempts++
		return fmt.Errorf("%w: empty intersection", ErrNoData)
	})
	if !errors.Is(err, ErrNoData) {
		t.Fatalf("expected ErrNoData, got %v", err)
	}
	if attempts != 1 {
		t.Fatalf("expected 1 attempt for ErrNoData, got %d", attempts)
	}
}

func TestParseMATSDateRange(t *testing.T) {
	start, end, ok := parseMATSDateRange("12/16/2025 10:00 - 12/25/2025 12:00")
	if !ok {
		t.Fatalf("expected valid date range to parse")
	}
	if start.Year() != 2025 || start.Month() != 12 || start.Day() != 16 || start.Hour() != 10 {
		t.Fatalf("unexpected start: %v", start)
	}
	if end.Year() != 2025 || end.Month() != 12 || end.Day() != 25 || end.Hour() != 12 {
		t.Fatalf("unexpected end: %v", end)
	}

	if _, _, ok := parseMATSDateRange("invalid"); ok {
		t.Fatalf("expected invalid range to return ok=false")
	}
}

func TestSetDateRangeJS(t *testing.T) {
	js := SetDateRangeJS("dates", "12/16/2025 10:00 - 12/25/2025 12:00")
	if !strings.Contains(js, "getInputElementForParamName('dates')") {
		t.Fatalf("expected JS to target dates parameter, got: %s", js)
	}
	if !strings.Contains(js, "apply.daterangepicker") {
		t.Fatalf("expected JS to sync daterangepicker, got: %s", js)
	}
}

func TestFetchChartWithModelsSkipsEmptyModel(t *testing.T) {
	c := NewClient(nil)
	c.SetLogger(func(string) {})

	models := []Model{
		{ID: "RRFS_A", Name: "RRFS_A"},
		{ID: "HRRR_OPS", Name: "HRRR_OPS"},
		{ID: "Dec16_26", Name: "Dec16_26"},
	}

	t.Run("drops empty model and plots remaining pair", func(t *testing.T) {
		outPath := filepath.Join(t.TempDir(), "ua_ts_12h.png")
		var finalModels []string
		err := c.fetchChartWithModels(context.Background(), "ua_ts_12h.png", outPath, "TEST", models, func(active []Model, targetPath string) error {
			for _, m := range active {
				if m.ID == "RRFS_A" {
					return ErrNoData
				}
			}
			finalModels = nil
			for _, m := range active {
				finalModels = append(finalModels, m.ID)
			}
			return os.WriteFile(targetPath, []byte(strings.Repeat("pngdata-", 200)), 0o644)
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(finalModels) != 2 || finalModels[0] != "HRRR_OPS" || finalModels[1] != "Dec16_26" {
			t.Fatalf("expected [HRRR_OPS Dec16_26], got %v", finalModels)
		}
		if !isFileValid(outPath) {
			t.Fatalf("expected output PNG to exist at %s", outPath)
		}
	})

	t.Run("renames single valid model probe output", func(t *testing.T) {
		outPath := filepath.Join(t.TempDir(), "ua_ts_48h.png")
		payload := strings.Repeat("single-png-", 200)
		err := c.fetchChartWithModels(context.Background(), "ua_ts_48h.png", outPath, "TEST", models, func(active []Model, targetPath string) error {
			for _, m := range active {
				if m.ID != "Dec16_26" {
					return ErrNoData
				}
			}
			return os.WriteFile(targetPath, []byte(payload), 0o644)
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		data, readErr := os.ReadFile(outPath)
		if readErr != nil || string(data) != payload {
			t.Fatalf("expected %d-byte payload at %s, got %d bytes (err=%v)", len(payload), outPath, len(data), readErr)
		}
	})

	t.Run("all models empty leaves slot empty", func(t *testing.T) {
		outPath := filepath.Join(t.TempDir(), "ua_empty.png")
		err := c.fetchChartWithModels(context.Background(), "ua_empty.png", outPath, "TEST", models, func(active []Model, targetPath string) error {
			return ErrNoData
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if _, statErr := os.Stat(outPath); !os.IsNotExist(statErr) {
			t.Fatalf("expected no PNG file when all models return ErrNoData")
		}
	})
}

func TestPlotButtonSelector(t *testing.T) {
	if got := plotButtonSelector(true); got != "#plotMatched" {
		t.Fatalf("expected #plotMatched for matched=true, got %q", got)
	}
	if got := plotButtonSelector(false); got != "#plotUnmatched" {
		t.Fatalf("expected #plotUnmatched for matched=false, got %q", got)
	}
}
