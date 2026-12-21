package mats

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSanitizeURLForLog(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{
			in:   "https://login.microsoftonline.com/common/oauth2/authorize?client_id=abc&code=secret&state=xyz#frag",
			want: "https://login.microsoftonline.com/common/oauth2/authorize",
		},
		{
			in:   "https://gsl.noaa.gov/mats/surface",
			want: "https://gsl.noaa.gov/mats/surface",
		},
		{
			in:   "",
			want: "",
		},
	}
	for _, tc := range cases {
		if got := SanitizeURLForLog(tc.in); got != tc.want {
			t.Errorf("SanitizeURLForLog(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestIsAuthURLAndIsMATSHostURL(t *testing.T) {
	authURLs := []string{
		"https://noaa.cloudflareaccess.com/cdn-cgi/access/login/gsl.noaa.gov",
		"https://login.microsoftonline.com/tenant/oauth2/v2.0/authorize",
		"https://gsl.noaa.gov/cdn-cgi/access/login",
		"https://sso.noaa.gov/login",
	}
	for _, u := range authURLs {
		if !IsAuthURL(u) {
			t.Errorf("expected IsAuthURL(%q) = true", u)
		}
		if IsMATSHostURL(u) {
			t.Errorf("expected IsMATSHostURL(%q) = false", u)
		}
	}

	matsURLs := []string{
		"https://gsl.noaa.gov/mats/surface",
		"https://gsl.noaa.gov/mats/upperair",
	}
	for _, u := range matsURLs {
		if IsAuthURL(u) {
			t.Errorf("expected IsAuthURL(%q) = false", u)
		}
		if !IsMATSHostURL(u) {
			t.Errorf("expected IsMATSHostURL(%q) = true", u)
		}
	}
}

func TestRetryFetchAbortsImmediatelyOnErrAuthRequired(t *testing.T) {
	c := NewClient(nil)
	attempts := 0
	err := c.RetryFetch(context.Background(), "auth-test", 3, 5*time.Second, func() error {
		attempts++
		return fmt.Errorf("%w (redirected to https://noaa.cloudflareaccess.com/login)", ErrAuthRequired)
	})
	if !errors.Is(err, ErrAuthRequired) {
		t.Fatalf("expected ErrAuthRequired, got %v", err)
	}
	if attempts != 1 {
		t.Fatalf("expected RetryFetch to abort after 1 attempt on ErrAuthRequired, got %d", attempts)
	}
	if isRateLimited(err) {
		t.Fatalf("expected isRateLimited(ErrAuthRequired) = false")
	}
}

func TestFetchChartWithModelsAbortsOnErrAuthRequired(t *testing.T) {
	c := NewClient(nil)
	outPath := filepath.Join(t.TempDir(), "chart.png")
	models := []Model{{ID: "M1", Name: "M1"}, {ID: "M2", Name: "M2"}}
	calls := 0
	err := c.fetchChartWithModels(context.Background(), "chart.png", outPath, "TEST", models, func(active []Model, targetPath string) error {
		calls++
		return ErrAuthRequired
	})
	if !errors.Is(err, ErrAuthRequired) {
		t.Fatalf("expected ErrAuthRequired to propagate, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected no individual model probing on ErrAuthRequired, got %d calls", calls)
	}
	if _, statErr := os.Stat(outPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected no PNG file written on ErrAuthRequired")
	}
}
