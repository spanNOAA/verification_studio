package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"verification_studio/browser"
	"verification_studio/hpc"
	"verification_studio/mats"
	"verification_studio/mrms"
	"verification_studio/report"
)

// Request defines the options for a verification execution run.
type Request struct {
	Title        string          `json:"title"`
	OutputDir    string          `json:"output_dir"`
	ReportName   string          `json:"report_name"`
	ModelsText   string          `json:"models_text"`
	SfcDates     string          `json:"sfc_dates"`
	UaDates      string          `json:"ua_dates"`
	RadarDates   string          `json:"radar_dates"`
	CeilVisDates string          `json:"ceilvis_dates"`
	Regions      []string        `json:"regions"`
	SkipFetch         bool            `json:"skip_fetch"`
	ForceFetch        bool            `json:"force_fetch"`
	IncludeCref       bool            `json:"include_cref"`
	UseVisibleBrowser bool            `json:"use_visible_browser"`
	RadarCases        json.RawMessage `json:"radar_cases"`
	SfcLeads     []string        `json:"sfc_leads"`
	UaLeads      []string        `json:"ua_leads"`
	UaTSLeads    []string        `json:"ua_ts_leads"`
	RadarLeads   []string        `json:"radar_leads"`
	CeilVisLeads []string        `json:"ceilvis_leads"`
}

// ExtractShortName derives a concise, readable experiment name from a MATS model ID.
func ExtractShortName(modelID string) string {
	mid := strings.TrimSpace(modelID)
	var name string
	if strings.Contains(mid, "_ret_") {
		parts := strings.SplitN(mid, "_ret_", 2)
		name = parts[1]
	} else if strings.Contains(mid, "_ret") {
		parts := strings.SplitN(mid, "_ret", 2)
		name = strings.TrimLeft(parts[1], "_")
	} else {
		parts := strings.Split(mid, "_")
		name = parts[len(parts)-1]
	}

	lower := strings.ToLower(name)
	if idx := strings.Index(lower, "retv"); idx >= 0 {
		name = name[idx:]
	}

	re := regexp.MustCompile(`[^a-zA-Z0-9._-]`)
	return re.ReplaceAllString(name, "_")
}

// ParseModelEntry parses a line from the Models input box.
func ParseModelEntry(entry string) mats.Model {
	entry = strings.TrimSpace(entry)
	var customName string

	if strings.Contains(entry, ":") && strings.Contains(entry, " - ") {
		partsDash := strings.SplitN(entry, " - ", 2)
		if strings.Contains(partsDash[0], ":") && !strings.Contains(strings.SplitN(partsDash[0], ":", 2)[0], "/") {
			pName := strings.SplitN(partsDash[0], ":", 2)
			customName = strings.TrimSpace(pName[0])
			entry = strings.TrimSpace(pName[1]) + " - " + strings.TrimSpace(partsDash[1])
		}
	} else if strings.Contains(entry, ":") && !strings.Contains(entry, " - ") {
		parts := strings.SplitN(entry, ":", 2)
		if !strings.Contains(parts[0], "/") {
			customName = strings.TrimSpace(parts[0])
			entry = strings.TrimSpace(parts[1])
		}
	}

	var modelID, cluster, path string
	if strings.Contains(entry, " - ") {
		parts := strings.SplitN(entry, " - ", 2)
		modelID = strings.TrimSpace(parts[0])
		pathSpec := strings.TrimSpace(parts[1])
		if strings.Contains(pathSpec, ":") && !strings.HasPrefix(pathSpec, "/") {
			subParts := strings.SplitN(pathSpec, ":", 2)
			cPart := strings.TrimSpace(subParts[0])
			if strings.Contains(cPart, "@") {
				atParts := strings.SplitN(cPart, "@", 2)
				cPart = atParts[1]
			}
			cluster = strings.ToLower(strings.TrimSpace(cPart))
			path = strings.TrimSpace(subParts[1])
		} else {
			path = pathSpec
		}
	} else {
		modelID = entry
	}

	cluster = hpc.NormalizeCluster(cluster, path)
	name := customName
	if name == "" {
		name = ExtractShortName(modelID)
	}
	re := regexp.MustCompile(`[^a-zA-Z0-9._-]`)
	name = re.ReplaceAllString(name, "_")

	return mats.Model{
		ID:      modelID,
		Name:    name,
		Cluster: cluster,
		Path:    path,
	}
}

// ParseModels parses all non-empty lines and assigns distinct high-contrast colors.
func ParseModels(modelsText string) []mats.Model {
	lines := strings.Split(modelsText, "\n")
	var models []mats.Model
	idx := 0
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		m := ParseModelEntry(l)
		m.Color = mats.DefaultPalette[idx%len(mats.DefaultPalette)]
		models = append(models, m)
		idx++
	}
	return models
}

// ParseRadarCases decodes case studies from JSON array.
func ParseRadarCases(raw json.RawMessage) []hpc.RadarCase {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}

	var rawItems []json.RawMessage
	if err := json.Unmarshal(raw, &rawItems); err != nil {
		return nil
	}

	var cases []hpc.RadarCase
	idx := 1
	for _, item := range rawItems {
		// Try object format: {"date": "2024-05-08", "cycle": "00", "fhrs": [1, 3]}
		type caseObj struct {
			Date  any   `json:"date"`
			Cycle any   `json:"cycle"`
			Fhrs  []int `json:"fhrs"`
		}
		var co caseObj
		if err := json.Unmarshal(item, &co); err == nil && co.Date != nil {
			cdate := strings.ReplaceAll(fmt.Sprintf("%v", co.Date), "-", "")
			cycleInt, _ := strconv.Atoi(fmt.Sprintf("%v", co.Cycle))
			cycleStr := fmt.Sprintf("%02d", cycleInt)

			monDay := cdate
			if t, err := time.Parse("20060102", cdate); err == nil {
				monDay = fmt.Sprintf("%s %d", t.Format("Jan"), t.Day())
			}

			for _, fhr := range co.Fhrs {
				title := fmt.Sprintf("%d-h fcst from %sZ %s", fhr, cycleStr, monDay)
				cases = append(cases, hpc.RadarCase{
					Index: strconv.Itoa(idx),
					Date:  cdate,
					Cycle: cycleStr,
					Fhr:   fhr,
					Title: title,
				})
				idx++
			}
			continue
		}

		// Try array format: [orig_idx, cdate, cycle, fhr, case_title]
		var arr []any
		if err := json.Unmarshal(item, &arr); err == nil && len(arr) >= 5 {
			fhr, _ := strconv.Atoi(fmt.Sprintf("%v", arr[3]))
			cases = append(cases, hpc.RadarCase{
				Index: fmt.Sprintf("%v", arr[0]),
				Date:  fmt.Sprintf("%v", arr[1]),
				Cycle: fmt.Sprintf("%v", arr[2]),
				Fhr:   fhr,
				Title: fmt.Sprintf("%v", arr[4]),
			})
			idx++
		}
	}

	return cases
}

// Run executes the complete verification workflow in pure Go.
func Run(ctx context.Context, req Request, logFn func(string)) error {
	startTime := time.Now()
	defer func() {
		// Automatically disconnect and terminate background HPC session daemons
		hpc.DisconnectAll()
	}()

	log := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		if logFn != nil {
			logFn(msg)
		}
		fmt.Print(msg)
	}

	radarDates := strings.TrimSpace(req.RadarDates)
	if radarDates == "" {
		radarDates = req.SfcDates
	}
	ceilvisDates := strings.TrimSpace(req.CeilVisDates)
	if ceilvisDates == "" {
		ceilvisDates = req.SfcDates
	}

	sfcLeads := mats.ResolveLeadHours(req.SfcLeads, mats.DefaultSurfaceLeads)
	uaLeads := mats.ResolveLeadHours(req.UaLeads, mats.DefaultUpperAirLeads)
	uaTSLeads := mats.ResolveLeadHours(req.UaTSLeads, mats.DefaultUpperAirTSLeads)
	radarLeads := mats.ResolveLeadHours(req.RadarLeads, mats.DefaultRadarLeads)
	ceilvisLeads := mats.ResolveLeadHours(req.CeilVisLeads, mats.DefaultCeilVisLeads)

	formatLeads := func(leads []string) string {
		if len(leads) == 0 {
			return "Skipped"
		}
		return fmt.Sprintf("%v", leads)
	}

	log("\n==================================================================\n")
	log(" Initializing Verification Pipeline...\n")
	log(" Title   : %s\n", req.Title)
	log(" Output  : %s\n", req.OutputDir)
	log(" Report  : %s (.pptx / .html)\n", req.ReportName)
	log(" Periods : Surface [%s] | Upper-Air [%s] | Radar [%s] | Ceil/Vis [%s]\n", req.SfcDates, req.UaDates, radarDates, ceilvisDates)
	log(" Leads   : Sfc %s | UA Prof %s | UA TS %s | Radar %s | Ceil/Vis %s\n",
		formatLeads(sfcLeads), formatLeads(uaLeads), formatLeads(uaTSLeads), formatLeads(radarLeads), formatLeads(ceilvisLeads))
	log("==================================================================\n\n")

	models := ParseModels(req.ModelsText)
	if len(models) == 0 {
		return fmt.Errorf("no valid models specified in configuration")
	}

	colorMap := make(map[string]string)
	log("Configured Evaluated Experiments (%d):\n", len(models))
	for _, m := range models {
		colorMap[m.ID] = m.Color
		colorMap[m.Name] = m.Color
		remoteInfo := ""
		if m.Path != "" {
			remoteInfo = fmt.Sprintf(" -> %s:%s", m.Cluster, m.Path)
		}
		log("  • %s (%s) [%s]%s\n", m.Name, m.ID, m.Color, remoteInfo)
	}
	log("\n")

	// Setup directories (matsDir cache invalidation is deferred until MATS auth preflight succeeds)
	matsDir := filepath.Join(req.OutputDir, "mats")
	crefDir := filepath.Join(req.OutputDir, "cref")
	if err := os.MkdirAll(matsDir, 0o755); err != nil {
		return fmt.Errorf("failed to create mats directory: %w", err)
	}
	if req.IncludeCref {
		if err := os.MkdirAll(crefDir, 0o755); err != nil {
			return fmt.Errorf("failed to create cref directory: %w", err)
		}
	}

	regions := req.Regions
	if len(regions) == 0 {
		regions = []string{"all"}
	}

	radarCases := ParseRadarCases(req.RadarCases)
	hasRadarCases := req.IncludeCref && len(radarCases) > 0

	// 1. Launch Chromium Browser Session backed by dedicated MATS profile
	modeLabel := "headless"
	var browserInfo *browser.BrowserInfo
	if req.UseVisibleBrowser {
		modeLabel = "visible"
		fb, fbErr := browser.FindFullBrowser()
		if fbErr != nil {
			return fbErr
		}
		browserInfo = fb
	}
	matsProfileDir, profileErr := browser.MATSProfileDir()
	if profileErr != nil {
		return fmt.Errorf("failed to prepare MATS browser profile: %w", profileErr)
	}
	log(">>> Initializing host Chromium browser session (%s, profile: %s)...\n", modeLabel, matsProfileDir)
	session, err := browser.NewSessionWithOptions(ctx, browser.SessionOptions{
		Headless:    !req.UseVisibleBrowser,
		UserDataDir: matsProfileDir,
		BrowserInfo: browserInfo,
	})
	if err != nil {
		return fmt.Errorf("failed to launch browser: %w", err)
	}
	defer session.Close()
	log("  Browser running: %s\n\n", session.Path())

	matsClient := mats.NewClient(session)
	matsClient.SetLogger(func(s string) { log("%s", s) })
	mrmsClient := mrms.NewClient(session)
	mrmsClient.SetLogger(func(s string) { log("%s", s) })

	// Calculate dynamic stage weights
	// Standard stages:
	// 1. Surface Dieoff
	// 2. Surface Time Series
	// 3. Upper Air RAOBs Dieoff
	// 4. Upper Air RAOBs Profiles
	// 5. Upper Air AMDAR
	// 6. Radar Reflectivity
	// 7. Cloud Ceiling
	// 8. Visibility
	// + 9. HPC Remote Images (if cases)
	// + 10. MRMS Radar Observations (if cases)
	// + 11. Presentation Reports (PPTX + HTML)

	totalStages := 7
	if len(sfcLeads) > 0 {
		totalStages++
	}
	if len(uaLeads) > 0 {
		totalStages++
	}
	if len(uaTSLeads) > 0 {
		totalStages++
	}
	if hasRadarCases {
		totalStages += 2
	}

	reportProgress := func(stageNum int, stagePct int, stageTitle string) {
		overallPct := int((float64(stageNum-1)/float64(totalStages))*100.0 + (float64(stagePct)/100.0)*(100.0/float64(totalStages)))
		if overallPct > 100 {
			overallPct = 100
		}
		log("[PROGRESS: %d%%, stage=%d%%] [%s]\n", overallPct, stagePct, stageTitle)
	}

	stageIdx := 0

	if !req.SkipFetch {
		checkCanceled := func(err error) bool {
			return errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled)
		}

		isolateBrowser := func(stageName string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if rErr := session.Restart(ctx); rErr != nil {
				if checkCanceled(rErr) {
					return context.Canceled
				}
				log("  [BROWSER REFRESH WARNING] Failed to isolate session for %s: %v\n", stageName, rErr)
			}
			return nil
		}

		// Preflight check MATS authentication before deleting any cached plots or requesting HPC MFA.
		log(">>> Verifying MATS authentication session...\n")
		authed, statusMsg, authErr := matsClient.CheckAuthStatus(ctx)
		if authErr != nil {
			if checkCanceled(authErr) {
				return context.Canceled
			}
			if errors.Is(authErr, mats.ErrAuthRequired) {
				log("  [MATS AUTH REQUIRED] %s\n", statusMsg)
				log("  [ACTION] Click 'Sign In to MATS' in the app (or run 'verification_studio mats-auth') to sign in with NOAA Entra ID or Email OTP, then retry.\n")
				return authErr
			}
			log("  [MATS AUTH WARNING] Preflight check returned: %s. Proceeding with caution...\n", statusMsg)
		} else if authed {
			log("  [MATS AUTH OK] %s\n\n", statusMsg)
		}

		// Invalidate cache only after auth preflight passes so unauthenticated runs never destroy cached plots.
		if req.ForceFetch {
			log("[FORCE REFRESH] 🔄 Force refresh enabled: invalidating all cached charts to ensure clean, fresh evaluation...\n")
			_ = os.RemoveAll(matsDir)
			if err := os.MkdirAll(matsDir, 0o755); err != nil {
				return fmt.Errorf("failed to recreate mats directory: %w", err)
			}
			if req.IncludeCref {
				_ = os.RemoveAll(crefDir)
				if err := os.MkdirAll(crefDir, 0o755); err != nil {
					return fmt.Errorf("failed to recreate cref directory: %w", err)
				}
			}
		}

		runMATSStage := func(stageName, progressTitle, logTitle, errTag string, fn func() error) error {
			// Reuse the single authenticated Chromium session across MATS stages (each chart runs in an isolated tab)
			// so session-only SSO / Cloudflare Access cookies are preserved between stages.
			stageIdx++
			log("\n>>> [%d/%d] %s...\n", stageIdx, totalStages, logTitle)
			reportProgress(stageIdx, 0, progressTitle)
			if err := fn(); err != nil {
				if checkCanceled(err) {
					return context.Canceled
				}
				if errors.Is(err, mats.ErrAuthRequired) {
					log("  [MATS AUTH REQUIRED] Session expired during %s. Stopping remaining MATS stages and preserving cached files.\n", stageName)
					return err
				}
				log("  [%s] %v\n", errTag, err)
			}
			return ctx.Err()
		}

		// Stage 1 & 2 (Optional, early): Remote HPC Radar Images & MRMS Observations
		// Running HPC retrieval first guarantees user can provide PIN/YubiKey MFA immediately at pipeline launch
		if hasRadarCases {
			if err := ctx.Err(); err != nil {
				return err
			}
			stageIdx++
			log(">>> [%d/%d] Retrieving Synoptic Radar Forecast Images from HPC Clusters...\n", stageIdx, totalStages)
			reportProgress(stageIdx, 0, "HPC Radar Retrieval")

			allCached, totalImg := false, 0
			if !req.ForceFetch {
				allCached, totalImg = hpc.AllRadarImagesCached(models, crefDir, radarCases)
			}

			if allCached && totalImg > 0 {
				log("  [ALL CACHED] All radar forecast images (%d files) already available locally. Skipping HPC authentication & retrieval.\n", totalImg)
				reportProgress(stageIdx, 100, "All cached locally")
			} else {
				err = hpc.DownloadRadarImages(ctx, models, crefDir, radarCases, req.ForceFetch, func(pct int, msg string) {
					reportProgress(stageIdx, pct, msg)
				}, func(s string) { log("%s", s) })
				if err != nil {
					if checkCanceled(err) {
						return context.Canceled
					}
					log("  [HPC RADAR ERROR] %v\n", err)
				}
			}

			if err := isolateBrowser("MRMS Observations"); err != nil {
				return err
			}
			stageIdx++
			log("\n>>> [%d/%d] Retrieving Observed MRMS Maps from NOAA NSSL Product Viewer...\n", stageIdx, totalStages)
			reportProgress(stageIdx, 0, "MRMS Observations")

			err = mrmsClient.FetchRadarImages(ctx, radarCases, crefDir, req.ForceFetch, func(pct int, msg string) {
				reportProgress(stageIdx, pct, msg)
			})
			if err != nil {
				if checkCanceled(err) {
					return context.Canceled
				}
				log("  [MRMS RADAR ERROR] %v\n", err)
			}
		}

		// Surface Dieoff
		if err := runMATSStage("Surface Dieoff", "Surface Dieoff", "Fetching Surface Dieoff Verification", "SURFACE ERROR", func() error {
			return matsClient.FetchSurfaceDieoff(ctx, models, req.SfcDates, colorMap, matsDir, regions, req.ForceFetch, func(curr, total int, msg string) {
				pct := int(float64(curr) / float64(total) * 100.0)
				reportProgress(stageIdx, pct, msg)
			})
		}); err != nil {
			return err
		}

		// Surface Time Series
		if len(sfcLeads) > 0 {
			title := fmt.Sprintf("Fetching Surface Time Series (%s)", strings.Join(sfcLeads, "h, ")+"h")
			if err := runMATSStage("Surface Time Series", "Surface Time Series", title, "SURFACE TS ERROR", func() error {
				return matsClient.FetchSurfaceTimeSeries(ctx, models, req.SfcDates, colorMap, matsDir, regions, sfcLeads, req.ForceFetch, func(curr, total int, msg string) {
					pct := int(float64(curr) / float64(total) * 100.0)
					reportProgress(stageIdx, pct, msg)
				})
			}); err != nil {
				return err
			}
		} else {
			log("\n>>> Surface Time Series skipped (0 lead hours selected).\n")
		}

		// Upper Air Dieoff against RAOBs
		if err := runMATSStage("Upper Air Dieoff", "Upper Air RAOBs Dieoff", "Fetching Upper Air Dieoff against RAOBs", "UPPER AIR ERROR", func() error {
			return matsClient.FetchUpperAirDieoff(ctx, models, req.UaDates, colorMap, matsDir, regions, req.ForceFetch, func(curr, total int, msg string) {
				pct := int(float64(curr) / float64(total) * 100.0)
				reportProgress(stageIdx, pct, msg)
			})
		}); err != nil {
			return err
		}

		// Upper Air Profiles
		if len(uaLeads) > 0 {
			title := fmt.Sprintf("Fetching Upper Air Profiles (%s)", strings.Join(uaLeads, "h, ")+"h")
			if err := runMATSStage("Upper Air Profiles", "Upper Air Profiles", title, "UPPER AIR PROFILE ERROR", func() error {
				return matsClient.FetchUpperAirProfiles(ctx, models, req.UaDates, colorMap, matsDir, regions, uaLeads, req.ForceFetch, func(curr, total int, msg string) {
					pct := int(float64(curr) / float64(total) * 100.0)
					reportProgress(stageIdx, pct, msg)
				})
			}); err != nil {
				return err
			}
		} else {
			log("\n>>> Upper Air Profiles skipped (0 lead hours selected).\n")
		}

		// Upper Air AMDAR
		amdarTitle := "Checking Upper Air AMDAR (Dieoff only)"
		if len(uaLeads) > 0 {
			amdarTitle = fmt.Sprintf("Checking Upper Air AMDAR (Dieoff + Profiles %s)", strings.Join(uaLeads, "h, ")+"h")
		}
		if err := runMATSStage("Upper Air AMDAR", "Upper Air AMDAR", amdarTitle, "AMDAR ERROR", func() error {
			return matsClient.FetchUpperAirAMDAR(ctx, models, req.UaDates, colorMap, matsDir, uaLeads, req.ForceFetch, func(curr, total int, msg string) {
				pct := int(float64(curr) / float64(total) * 100.0)
				reportProgress(stageIdx, pct, msg)
			})
		}); err != nil {
			return err
		}

		// Upper Air Time Series
		if len(uaTSLeads) > 0 {
			title := fmt.Sprintf("Fetching Upper Air Time Series (%s)", strings.Join(uaTSLeads, "h, ")+"h")
			if err := runMATSStage("Upper Air Time Series", "Upper Air Time Series", title, "UPPER AIR TS ERROR", func() error {
				return matsClient.FetchUpperAirTimeSeries(ctx, models, req.UaDates, colorMap, matsDir, regions, uaTSLeads, req.ForceFetch, func(curr, total int, msg string) {
					pct := int(float64(curr) / float64(total) * 100.0)
					reportProgress(stageIdx, pct, msg)
				})
			}); err != nil {
				return err
			}
		} else {
			log("\n>>> Upper Air Time Series skipped (0 lead hours selected).\n")
		}

		// Radar Composite Reflectivity
		radarTitle := "Fetching Radar Reflectivity (Dieoff only)"
		if len(radarLeads) > 0 {
			radarTitle = fmt.Sprintf("Fetching Radar Reflectivity (Dieoff + TS: %s)", strings.Join(radarLeads, "h, ")+"h")
		}
		if err := runMATSStage("Radar Reflectivity", "Radar Reflectivity", radarTitle, "RADAR ERROR", func() error {
			return matsClient.FetchReflectivity(ctx, models, radarDates, colorMap, matsDir, regions, radarLeads, req.ForceFetch, func(curr, total int, msg string) {
				pct := int(float64(curr) / float64(total) * 100.0)
				reportProgress(stageIdx, pct, msg)
			})
		}); err != nil {
			return err
		}

		// Cloud Ceiling
		ceilTitle := "Fetching Cloud Ceiling (Dieoff only)"
		if len(ceilvisLeads) > 0 {
			ceilTitle = fmt.Sprintf("Fetching Cloud Ceiling (Dieoff + TS: %s)", strings.Join(ceilvisLeads, "h, ")+"h")
		}
		if err := runMATSStage("Cloud Ceiling", "Cloud Ceiling", ceilTitle, "CEILING ERROR", func() error {
			return matsClient.FetchCeiling(ctx, models, ceilvisDates, colorMap, matsDir, regions, ceilvisLeads, req.ForceFetch, func(curr, total int, msg string) {
				pct := int(float64(curr) / float64(total) * 100.0)
				reportProgress(stageIdx, pct, msg)
			})
		}); err != nil {
			return err
		}

		// Visibility
		visTitle := "Fetching Visibility (Dieoff only)"
		if len(ceilvisLeads) > 0 {
			visTitle = fmt.Sprintf("Fetching Visibility (Dieoff + TS: %s)", strings.Join(ceilvisLeads, "h, ")+"h")
		}
		if err := runMATSStage("Visibility", "Visibility", visTitle, "VISIBILITY ERROR", func() error {
			return matsClient.FetchVisibility(ctx, models, ceilvisDates, colorMap, matsDir, regions, ceilvisLeads, req.ForceFetch, func(curr, total int, msg string) {
				pct := int(float64(curr) / float64(total) * 100.0)
				reportProgress(stageIdx, pct, msg)
			})
		}); err != nil {
			return err
		}
	} else {
		log(">>> [--skip-fetch] Skipping online data downloads; reusing cached local plots.\n")
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	// Final Stage: Presentation Generation (PPTX + HTML)
	stageIdx++
	log("\n>>> [%d/%d] Compiling Synchronized PowerPoint & HTML Presentations...\n", stageIdx, totalStages)
	reportProgress(stageIdx, 20, "Compiling Presentations")

	pptxPath := filepath.Join(req.OutputDir, req.ReportName+".pptx")
	htmlPath := filepath.Join(req.OutputDir, req.ReportName+".html")

	reportCfg := report.Config{
		Title: req.Title,
		Dates: report.DatesConfig{
			Surface:  req.SfcDates,
			UpperAir: req.UaDates,
			Radar:    radarDates,
			CeilVis:  ceilvisDates,
		},
		Models:       models,
		Regions:      regions,
		CrefDir:      crefDir,
		SkipCref:     !req.IncludeCref,
		RadarCases:   radarCases,
		SfcLeads:     sfcLeads,
		UaLeads:      uaLeads,
		UaTSLeads:    uaTSLeads,
		RadarLeads:   radarLeads,
		CeilVisLeads: ceilvisLeads,
	}

	slidesData, err := report.BuildPresentation(reportCfg, matsDir, pptxPath)
	if err != nil {
		return fmt.Errorf("failed to build PowerPoint presentation: %w", err)
	}

	reportProgress(stageIdx, 70, "Compiling HTML Report")
	if err := report.BuildHTMLReport(reportCfg, matsDir, htmlPath, slidesData); err != nil {
		return fmt.Errorf("failed to build HTML presentation: %w", err)
	}

	reportProgress(stageIdx, 100, "Generation Complete")

	elapsed := time.Since(startTime)
	log("\n==================================================================\n")
	log(" [SUCCESS] Verification pipeline completed in %s!\n", elapsed.Round(time.Second))
	log("   • PowerPoint Presentation: %s\n", pptxPath)
	log("   • Interactive Web Report : %s\n", htmlPath)
	log("==================================================================\n")

	return nil
}
