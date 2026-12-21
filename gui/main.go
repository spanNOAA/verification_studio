package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/webview/webview_go"
	"verification_studio/browser"
	"verification_studio/hpc"
	"verification_studio/mats"
	"verification_studio/pipeline"
)

//go:embed ui.html
var uiHTML string

type PipelineRequest struct {
	Title        string          `json:"title"`
	OutputDir    string          `json:"output_dir"`
	ModelsText   string          `json:"models_text"`
	SfcDates     string          `json:"sfc_dates"`
	UaDates      string          `json:"ua_dates"`
	RadarDates   string          `json:"radar_dates"`
	CeilVisDates string          `json:"ceilvis_dates"`
	ReportName   string          `json:"report_name"`
	PptxName     string          `json:"pptx_name"`
	SkipFetch         bool            `json:"skip_fetch"`
	ForceFetch        bool            `json:"force_fetch"`
	IncludeCref       bool            `json:"include_cref"`
	UseVisibleBrowser bool            `json:"use_visible_browser"`
	RadarCases        json.RawMessage `json:"radar_cases"`
	Regions      []string        `json:"regions"`
	SfcLeads     []string        `json:"sfc_leads"`
	UaLeads      []string        `json:"ua_leads"`
	UaTSLeads    []string        `json:"ua_ts_leads"`
	RadarLeads   []string        `json:"radar_leads"`
	CeilVisLeads []string        `json:"ceilvis_leads"`
}

var (
	allowedPathsLock sync.RWMutex
	allowedPathsMap  = make(map[string]bool)

	pipelineMutex      sync.Mutex
	pipelineCancel     context.CancelFunc
	isPipelineRunning  bool
	isPipelineStopping bool

	matsAuthMutex     sync.Mutex
	matsAuthCancel    context.CancelFunc
	isMATSAuthRunning bool
)

func allowOpenPath(p string) {
	if p == "" {
		return
	}
	clean := filepath.Clean(p)
	if real, err := filepath.EvalSymlinks(clean); err == nil {
		clean = real
	}
	allowedPathsLock.Lock()
	defer allowedPathsLock.Unlock()
	allowedPathsMap[clean] = true
}

func validateDesktopDir(outDir string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = os.Getenv("HOME")
	}
	if home == "" {
		return "", fmt.Errorf("unable to determine user home directory")
	}
	desktopDir := filepath.Join(home, "Desktop")
	if err := os.MkdirAll(desktopDir, 0o755); err != nil {
		return "", fmt.Errorf("failed to access Desktop directory: %w", err)
	}

	realDesktop, err := filepath.EvalSymlinks(desktopDir)
	if err != nil {
		realDesktop = filepath.Clean(desktopDir)
	}

	cleanOut := filepath.Clean(outDir)
	if err := os.MkdirAll(cleanOut, 0o755); err != nil {
		return "", fmt.Errorf("failed to create output directory %s: %w", cleanOut, err)
	}

	realOut, err := filepath.EvalSymlinks(cleanOut)
	if err != nil {
		return "", fmt.Errorf("failed to resolve real path for output directory: %w", err)
	}

	rel, err := filepath.Rel(realDesktop, realOut)
	if err != nil {
		return "", fmt.Errorf("failed to calculate relative path: %w", err)
	}

	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("security restriction: GUI output directory must reside within ~/Desktop (got: %s)", cleanOut)
	}

	return realOut, nil
}

func validateReportName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "RRFSv2_Verification_Report", nil
	}
	if strings.ContainsAny(name, "/\\:*?\"<>|\r\n\x00") || strings.Contains(name, "..") {
		return "", fmt.Errorf("invalid report name '%s': report name cannot contain path separators, control characters, or '..'", name)
	}
	for _, ext := range []string{".pptx", ".html", ".ppt"} {
		if strings.HasSuffix(strings.ToLower(name), ext) {
			name = name[:len(name)-len(ext)]
		}
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return "RRFSv2_Verification_Report", nil
	}
	return name, nil
}

func isPathAllowedToOpen(targetPath string) bool {
	if targetPath == "" {
		return false
	}
	clean := filepath.Clean(targetPath)
	if real, err := filepath.EvalSymlinks(clean); err == nil {
		clean = real
	}
	allowedPathsLock.RLock()
	allowed := allowedPathsMap[clean]
	allowedPathsLock.RUnlock()
	if allowed {
		return true
	}
	// Also allow if it is a directory strictly inside ~/Desktop
	if fi, err := os.Stat(clean); err == nil && fi.IsDir() {
		if _, err := validateDesktopDir(clean); err == nil {
			return true
		}
	}
	return false
}

func chooseFolderNative() string {
	if runtime.GOOS == "darwin" {
		cmd := exec.Command("osascript", "-e", `POSIX path of (choose folder with prompt "Select Output Folder on Desktop" default location (path to desktop folder))`)
		out, err := cmd.Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	} else if runtime.GOOS == "windows" {
		psScript := `Add-Type -AssemblyName System.Windows.Forms; $f = New-Object System.Windows.Forms.FolderBrowserDialog; if ($f.ShowDialog() -eq 'OK') { $f.SelectedPath }`
		cmd := exec.Command("powershell", "-NoProfile", "-Command", psScript)
		out, err := cmd.Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	return ""
}

func openPath(targetPath string) {
	if targetPath == "" {
		return
	}
	if !isPathAllowedToOpen(targetPath) {
		fmt.Printf("[SECURITY BLOCKED] Disallowed path open attempt: %s\n", targetPath)
		return
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", targetPath)
	case "windows":
		cmd = exec.Command("cmd", "/c", "start", targetPath)
	default:
		cmd = exec.Command("xdg-open", targetPath)
	}
	_ = cmd.Start()
}

func main() {
	if runCLI(os.Args) {
		return
	}

	// Default output directory: dynamically resolve current user's Desktop directory
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = os.Getenv("HOME")
	}
	defaultOut := filepath.Join(home, "Desktop")
	if !strings.HasSuffix(defaultOut, string(filepath.Separator)) {
		defaultOut += string(filepath.Separator)
	}

	renderedHTML := strings.ReplaceAll(uiHTML, "__DEFAULT_OUTPUT_DIR__", defaultOut)

	w := webview.New(false)
	defer w.Destroy()

	initMacMenu()
	setWindowIcon(w.Window())

	w.SetTitle("NOAA GSL Verification Studio")
	w.SetSize(1160, 800, webview.HintNone)

	defer func() {
		pipelineMutex.Lock()
		if pipelineCancel != nil {
			pipelineCancel()
		}
		pipelineMutex.Unlock()
		matsAuthMutex.Lock()
		if matsAuthCancel != nil {
			matsAuthCancel()
		}
		matsAuthMutex.Unlock()
	}()

	// Bind native helper methods
	_ = w.Bind("quitApp", func() {
		pipelineMutex.Lock()
		if pipelineCancel != nil {
			pipelineCancel()
		}
		pipelineMutex.Unlock()
		matsAuthMutex.Lock()
		if matsAuthCancel != nil {
			matsAuthCancel()
		}
		matsAuthMutex.Unlock()
		w.Destroy()
		os.Exit(0)
	})

	_ = w.Bind("selectFolderDialog", func() string {
		return chooseFolderNative()
	})

	_ = w.Bind("openPathInOS", func(p string) {
		openPath(p)
	})

	_ = w.Bind("getDetectedHPCClusters", func(modelsText string) string {
		type DetectedHPCCluster struct {
			Cluster     string `json:"cluster"`
			DisplayName string `json:"display_name"`
			ModelAlias  string `json:"model_alias"`
			IsOnline    bool   `json:"is_online"`
		}
		models := pipeline.ParseModels(modelsText)
		seen := make(map[string]bool)
		var list []DetectedHPCCluster
		for _, m := range models {
			c := hpc.NormalizeCluster(m.Cluster, m.Path)
			if c != "" && !seen[c] {
				seen[c] = true
				online := hpc.IsOnline(c)
				displayName := c
				if info, ok := hpc.Clusters[c]; ok {
					parts := strings.Split(info.Description, "(")
					displayName = strings.TrimSpace(parts[0])
					if strings.HasPrefix(displayName, "NOAA RDHPCS ") {
						displayName = strings.TrimSpace(displayName[12:])
					}
				}
				list = append(list, DetectedHPCCluster{
					Cluster:     c,
					DisplayName: displayName,
					ModelAlias:  m.Name,
					IsOnline:    online,
				})
			}
		}
		data, _ := json.Marshal(list)
		return string(data)
	})

	_ = w.Bind("testHPCPreConnectNative", func(cluster string) {
		go func() {
			sendOutput := func(format string, args ...any) {
				msg := fmt.Sprintf(format, args...)
				b, _ := json.Marshal(msg)
				w.Dispatch(func() {
					w.Eval(fmt.Sprintf("appendLog(%s)", string(b)))
				})
			}
			sendOutput("\n>>> [HPC DIAGNOSTICS] Testing connection & auto-healing for [%s]...\n", cluster)
			online := hpc.EnsureConnection(context.Background(), cluster, nil, func(s string) {
				sendOutput("%s", s)
			})
			if online {
				sendOutput("  [HPC DIAGNOSTICS] >>> Connection to [%s] verified healthy & active!\n\n", cluster)
			} else {
				sendOutput("  [HPC DIAGNOSTICS] Connection attempt for [%s] did not complete.\n\n", cluster)
			}
			w.Dispatch(func() {
				w.Eval("refreshHPCClustersUI()")
			})
		}()
	})

	_ = w.Bind("pruneHPCSocketsNative", func() {
		go func() {
			sendOutput := func(format string, args ...any) {
				msg := fmt.Sprintf(format, args...)
				b, _ := json.Marshal(msg)
				w.Dispatch(func() {
					w.Eval(fmt.Sprintf("appendLog(%s)", string(b)))
				})
			}
			sendOutput("\n>>> [HPC MAINTENANCE] Cleaning up stale sockets and disconnecting idle daemons...\n")
			hpc.DisconnectAll()
			sendOutput("  [HPC MAINTENANCE] Disconnected daemons and cleared stale sockets.\n\n")
			w.Dispatch(func() {
				w.Eval("refreshHPCClustersUI()")
			})
		}()
	})

	emitLog := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		b, _ := json.Marshal(msg)
		w.Dispatch(func() {
			w.Eval(fmt.Sprintf("appendLog(%s)", string(b)))
		})
	}

	emitMATSAuthStatus := func(status, detail string) {
		sb, _ := json.Marshal(status)
		db, _ := json.Marshal(detail)
		w.Dispatch(func() {
			w.Eval(fmt.Sprintf("onMATSAuthStatus(%s, %s)", string(sb), string(db)))
		})
	}

	_ = w.Bind("checkMATSAuthStatusNative", func(useVisible bool) {
		pipelineMutex.Lock()
		running := isPipelineRunning
		pipelineMutex.Unlock()
		if running {
			emitMATSAuthStatus("busy", "Pipeline is currently running")
			return
		}
		matsAuthMutex.Lock()
		if isMATSAuthRunning {
			matsAuthMutex.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		matsAuthCancel = cancel
		isMATSAuthRunning = true
		matsAuthMutex.Unlock()

		emitMATSAuthStatus("checking", "Checking MATS session...")
		go func() {
			defer func() {
				cancel()
				matsAuthMutex.Lock()
				isMATSAuthRunning = false
				matsAuthCancel = nil
				matsAuthMutex.Unlock()
			}()
			authed, detail, err := mats.CheckStoredAuthStatus(ctx, !useVisible, "")
			if errors.Is(err, context.Canceled) {
				emitMATSAuthStatus("unknown", "Status check canceled")
				return
			}
			if authed {
				emitMATSAuthStatus("signed_in", detail)
				emitLog("  [MATS AUTH] %s\n", detail)
				return
			}
			if errors.Is(err, mats.ErrAuthRequired) {
				emitMATSAuthStatus("login_required", detail)
				emitLog("  [MATS AUTH] %s\n", detail)
				return
			}
			emitMATSAuthStatus("error", detail)
			emitLog("  [MATS AUTH WARNING] Status check failed: %s\n", detail)
		}()
	})

	_ = w.Bind("openMATSLoginWindowNative", func() {
		pipelineMutex.Lock()
		running := isPipelineRunning
		pipelineMutex.Unlock()
		if running {
			emitLog("\n[MATS AUTH WARNING] Cannot open login window while verification pipeline is running.\n")
			return
		}
		matsAuthMutex.Lock()
		if isMATSAuthRunning {
			matsAuthMutex.Unlock()
			emitLog("\n[MATS AUTH] A MATS sign-in window or check is already active.\n")
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		matsAuthCancel = cancel
		isMATSAuthRunning = true
		matsAuthMutex.Unlock()

		emitMATSAuthStatus("signing_in", "Waiting for sign-in in browser window...")
		emitLog("\n>>> [MATS AUTH] Launching visible browser window for NOAA Entra ID / Email OTP sign-in...\n")
		go func() {
			defer func() {
				cancel()
				matsAuthMutex.Lock()
				isMATSAuthRunning = false
				matsAuthCancel = nil
				matsAuthMutex.Unlock()
			}()
			err := mats.InteractiveLogin(ctx, mats.DefaultMATSAuthURL, "", func(msg string) {
				emitLog("  [MATS AUTH] %s\n", msg)
			})
			if err != nil {
				if errors.Is(err, context.Canceled) {
					emitMATSAuthStatus("unknown", "Sign-in canceled")
					emitLog("  [MATS AUTH] Sign-in canceled.\n\n")
					return
				}
				emitMATSAuthStatus("login_required", err.Error())
				emitLog("  [MATS AUTH ERROR] %v\n\n", err)
				return
			}
			emitMATSAuthStatus("signed_in", "Signed in to MATS")
			emitLog("  [MATS AUTH OK] MATS session saved successfully. You can now start generation.\n\n")
		}()
	})

	_ = w.Bind("clearMATSAuthSessionNative", func() {
		pipelineMutex.Lock()
		running := isPipelineRunning
		pipelineMutex.Unlock()
		if running {
			emitLog("\n[MATS AUTH WARNING] Stop the verification pipeline before clearing the MATS session.\n")
			return
		}
		matsAuthMutex.Lock()
		if matsAuthCancel != nil {
			matsAuthCancel()
		}
		matsAuthMutex.Unlock()
		go func() {
			if err := browser.ClearMATSProfile(""); err != nil {
				emitLog("\n[MATS AUTH ERROR] Failed to clear saved MATS session: %v\n\n", err)
				emitMATSAuthStatus("error", err.Error())
				return
			}
			emitMATSAuthStatus("login_required", "Saved MATS session cleared")
			emitLog("\n>>> [MATS AUTH] Saved MATS browser session cleared.\n\n")
		}()
	})

	_ = w.Bind("stopPipelineNative", func() {
		pipelineMutex.Lock()
		if isPipelineRunning && !isPipelineStopping && pipelineCancel != nil {
			isPipelineStopping = true
			cancel := pipelineCancel
			pipelineMutex.Unlock()
			b, _ := json.Marshal("\n[USER ACTION] ⏹ Stop request received. Terminating verification pipeline...\n")
			w.Dispatch(func() {
				w.Eval(fmt.Sprintf("appendLog(%s)", string(b)))
			})
			cancel()
		} else {
			pipelineMutex.Unlock()
		}
	})

	_ = w.Bind("runPipelineNative", func(payloadJSON string) {
		matsAuthMutex.Lock()
		authBusy := isMATSAuthRunning
		matsAuthMutex.Unlock()
		if authBusy {
			b, _ := json.Marshal("\n[WARNING] Please finish or close the active MATS sign-in window before starting the pipeline.\n")
			w.Dispatch(func() {
				w.Eval(fmt.Sprintf("appendLog(%s)", string(b)))
			})
			return
		}
		pipelineMutex.Lock()
		if isPipelineRunning {
			pipelineMutex.Unlock()
			b, _ := json.Marshal("\n[WARNING] Verification pipeline is already running.\n")
			w.Dispatch(func() {
				w.Eval(fmt.Sprintf("appendLog(%s)", string(b)))
			})
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		pipelineCancel = cancel
		isPipelineRunning = true
		isPipelineStopping = false
		pipelineMutex.Unlock()

		var req PipelineRequest
		if err := json.Unmarshal([]byte(payloadJSON), &req); err != nil {
			pipelineMutex.Lock()
			isPipelineRunning = false
			pipelineCancel = nil
			pipelineMutex.Unlock()
			b, _ := json.Marshal(fmt.Sprintf("\n[ERROR] Failed to parse input parameters: %v\n", err))
			w.Dispatch(func() {
				w.Eval(fmt.Sprintf("appendLog(%s)", string(b)))
				w.Eval("onPipelineFinished(false, 'Parameter parsing error')")
			})
			return
		}

		go func() {
			// 1. Strict security validation: Output directory MUST be strictly within ~/Desktop
			validOutDir, err := validateDesktopDir(req.OutputDir)
			if err != nil {
				pipelineMutex.Lock()
				isPipelineRunning = false
				pipelineCancel = nil
				pipelineMutex.Unlock()
				errMsg := fmt.Sprintf("\n[SECURITY ERROR] %v\n", err)
				b, _ := json.Marshal(errMsg)
				w.Dispatch(func() {
					w.Eval(fmt.Sprintf("appendLog(%s)", string(b)))
					w.Eval("onPipelineFinished(false, 'Output directory must be within ~/Desktop')")
				})
				return
			}

			// 2. Strict security validation: Report name cannot contain traversal or path separators
			rawName := req.ReportName
			if rawName == "" {
				rawName = req.PptxName
			}
			baseName, err := validateReportName(rawName)
			if err != nil {
				pipelineMutex.Lock()
				isPipelineRunning = false
				pipelineCancel = nil
				pipelineMutex.Unlock()
				errMsg := fmt.Sprintf("\n[SECURITY ERROR] %v\n", err)
				b, _ := json.Marshal(errMsg)
				w.Dispatch(func() {
					w.Eval(fmt.Sprintf("appendLog(%s)", string(b)))
					w.Eval("onPipelineFinished(false, 'Invalid report name')")
				})
				return
			}

			pptxPath := filepath.Join(validOutDir, baseName+".pptx")
			htmlPath := filepath.Join(validOutDir, baseName+".html")

			// Authorize UI to open these specific paths
			allowOpenPath(validOutDir)
			allowOpenPath(pptxPath)
			allowOpenPath(htmlPath)

			reportTitle := strings.TrimSpace(req.Title)
			if reportTitle == "" {
				reportTitle = "RRFSv2 Model Verification & Performance Evaluation"
			}

			sendOutput := func(text string) {
				b, _ := json.Marshal(text)
				w.Dispatch(func() {
					w.Eval(fmt.Sprintf("appendLog(%s)", string(b)))
				})
			}

			pipeReq := pipeline.Request{
				Title:        reportTitle,
				OutputDir:    validOutDir,
				ReportName:   baseName,
				ModelsText:   req.ModelsText,
				SfcDates:     req.SfcDates,
				UaDates:      req.UaDates,
				RadarDates:   req.RadarDates,
				CeilVisDates: req.CeilVisDates,
				Regions:      req.Regions,
				SkipFetch:         req.SkipFetch,
				ForceFetch:        req.ForceFetch,
				IncludeCref:       req.IncludeCref,
				UseVisibleBrowser: req.UseVisibleBrowser,
				RadarCases:        req.RadarCases,
				SfcLeads:     req.SfcLeads,
				UaLeads:      req.UaLeads,
				UaTSLeads:    req.UaTSLeads,
				RadarLeads:   req.RadarLeads,
				CeilVisLeads: req.CeilVisLeads,
			}

			pipeErr := pipeline.Run(ctx, pipeReq, sendOutput)

			pipelineMutex.Lock()
			wasStopped := isPipelineStopping
			isPipelineRunning = false
			isPipelineStopping = false
			pipelineCancel = nil
			pipelineMutex.Unlock()

			if wasStopped {
				sendOutput("\n[STOPPED] ⏹ Verification pipeline was stopped by user.\n")
				w.Dispatch(func() {
					w.Eval("onPipelineFinished(false, 'Pipeline stopped by user')")
				})
			} else if errors.Is(pipeErr, mats.ErrAuthRequired) {
				emitMATSAuthStatus("login_required", "MATS login required (NOAA Entra ID or Email OTP)")
				sendOutput(fmt.Sprintf("\n[MATS AUTH REQUIRED] %v\n", pipeErr))
				msgJSON, _ := json.Marshal(pipeErr.Error())
				w.Dispatch(func() {
					w.Eval(fmt.Sprintf("onPipelineFinished(false, %s)", string(msgJSON)))
					w.Eval("showMATSAuthModal()")
				})
			} else if pipeErr != nil {
				sendOutput(fmt.Sprintf("\n[ERROR] Execution interrupted or exited with error: %v\n", pipeErr))
				msgJSON, _ := json.Marshal(fmt.Sprintf("Execution error: %v", pipeErr))
				w.Dispatch(func() {
					w.Eval(fmt.Sprintf("onPipelineFinished(false, %s)", string(msgJSON)))
				})
			} else {
				sendOutput(fmt.Sprintf("\n[SUCCESS] Verification pipeline completed successfully! Synchronized PPT and HTML presentations generated:\n  • PPT : %s\n  • HTML: %s\n", pptxPath, htmlPath))
				w.Dispatch(func() {
					w.Eval("onPipelineFinished(true, 'Generation complete')")
				})
			}
		}()
	})

	w.SetHtml(renderedHTML)
	w.Run()
}
