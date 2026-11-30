package hpc

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"verification_studio/mats"
)

func TestDetectTunnelPortEmpty(t *testing.T) {
	port := DetectTunnelPort("")
	if port != 0 {
		t.Errorf("expected 0 for empty host, got %d", port)
	}
}

func TestIsPortOccupied(t *testing.T) {
	// 1. Port 0 should be false
	if IsPortOccupied(0) {
		t.Errorf("expected false for port 0")
	}

	// 2. Bind a temporary ephemeral listener
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to listen on ephemeral port: %v", err)
	}
	defer l.Close()

	addr := l.Addr().(*net.TCPAddr)
	occupiedPort := addr.Port

	if !IsPortOccupied(occupiedPort) {
		t.Errorf("expected port %d to be reported as occupied", occupiedPort)
	}
}

func TestFindPIDsOnPortInvalid(t *testing.T) {
	pids := FindPIDsOnPort(-1)
	if len(pids) != 0 {
		t.Errorf("expected empty pids for negative port, got %v", pids)
	}
}

func TestPreflightSelfHealSafe(t *testing.T) {
	// Verify that calling PreflightSelfHeal on an unsupported or empty target does not crash
	var logged []string
	logger := func(s string) {
		logged = append(logged, s)
	}
	PreflightSelfHeal("", logger)
	PreflightSelfHeal("non-existent-cluster-999", logger)

	if len(logged) > 0 {
		t.Logf("logged messages: %v", logged)
	}
}

func TestCleanKnownHostEntryEmpty(t *testing.T) {
	// Should not panic or fail on empty input
	CleanKnownHostEntry("")
}

func TestEnsureConnectionAndDownloadCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	start := time.Now()
	ok := EnsureConnection(ctx, "gaea-c6", nil, func(string) {})
	if ok {
		t.Fatalf("expected EnsureConnection to return false when canceled")
	}
	if time.Since(start) > 100*time.Millisecond {
		t.Fatalf("EnsureConnection took too long on canceled context: %v", time.Since(start))
	}

	models := []mats.Model{{ID: "exp1", Name: "exp1", Cluster: "gaea-c6", Path: "/gpfs/f6/test"}}
	cases := []RadarCase{{Date: "20240508", Cycle: "00", Fhr: 1, Title: "1h"}}

	start = time.Now()
	err := DownloadRadarImages(ctx, models, t.TempDir(), cases, true, nil, func(string) {})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from DownloadRadarImages, got %v", err)
	}
	if time.Since(start) > 100*time.Millisecond {
		t.Fatalf("DownloadRadarImages took too long on canceled context: %v", time.Since(start))
	}
}
