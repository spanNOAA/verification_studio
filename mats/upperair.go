package mats

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
)

// UADieoffVar defines an evaluated upper air meteorology variable against RAOBs.
type UADieoffVar struct {
	MATSLabel string
	Tag       string
}

var UADieoffVars = []UADieoffVar{
	{MATSLabel: "Temperature", Tag: "temp"},
	{MATSLabel: "RHobT", Tag: "rh"},
	{MATSLabel: "Wind", Tag: "wind"},
}

// FetchUpperAirDieoff retrieves upper air dieoff verification against RAOBs across regions.
func (c *Client) FetchUpperAirDieoff(
	ctx context.Context,
	models []Model,
	uaDates string,
	colorMap map[string]string,
	outDir string,
	regions []string,
	forceFetch bool,
	onProgress func(current, total int, message string),
) error {
	if len(regions) == 0 {
		regions = []string{"all"}
	}

	validModels, err := c.CheckAvailableModels(ctx, "https://gsl.noaa.gov/mats/upperair", models, CheckOptions{
		Dates: uaDates,
	})
	if err != nil {
		if isCanceled(ctx, err) {
			return context.Canceled
		}
		if errors.Is(err, ErrAuthRequired) {
			return err
		}
		c.Log("  [UPPER AIR NOTICE] Failed to connect to MATS UpperAir: %v. Gracefully skipping.\n", err)
		return nil
	}
	if len(validModels) == 0 {
		c.Log("  [UPPER AIR WARNING] None of the requested models exist in MATS UpperAir database. Skipping.\n")
		return nil
	}

	totalSteps := len(regions) * len(UADieoffVars)
	currentStep := 0

	for _, reg := range regions {
		regTag := ""
		if reg != "all" {
			regTag = "_" + reg
		}
		regLabel := UpperAirRegionLabels[reg]
		if regLabel == "" {
			regLabel = "HRRR domain"
		}

		for _, v := range UADieoffVars {
			if err := ctx.Err(); err != nil {
				return err
			}
			currentStep++
			fn := fmt.Sprintf("ua_dieoff_%s%s.png", v.Tag, regTag)
			outPath := filepath.Join(outDir, fn)

			if onProgress != nil {
				onProgress(currentStep, totalSteps, fmt.Sprintf("Upper Air Dieoff (%s): %s", reg, v.MATSLabel))
			}

			if forceFetch || !isFileValid(outPath) {
				if err := c.fetchChartWithModels(ctx, fn, outPath, "UPPER AIR WARNING", validModels, func(active []Model, targetPath string) error {
					return c.fetchSingleUADieoff(active, uaDates, colorMap, regLabel, v.MATSLabel, targetPath)
				}); err != nil {
					return err
				}
			} else {
				c.Log("  [CACHE HIT] Using cached: %s\n", fn)
			}
		}
	}

	return nil
}

func (c *Client) fetchSingleUADieoff(
	models []Model,
	uaDates string,
	colorMap map[string]string,
	regLabel string,
	varLabel string,
	outPath string,
) error {
	tabCtx, cancel := c.session.NewTab(75 * time.Second)
	defer cancel()

	if err := c.OpenMATSPage(tabCtx, "https://gsl.noaa.gov/mats/upperair"); err != nil {
		return fmt.Errorf("failed to open MATS UpperAir page: %w", err)
	}
	if err := chromedp.Do(tabCtx, chromedp.SetValue("#plotTypes-selector", "Dieoff")); err != nil {
		return fmt.Errorf("failed to select Dieoff: %w", err)
	}

	time.Sleep(600 * time.Millisecond)

	// 1. Add RMSE curves
	for _, m := range models {
		js := strings.Join([]string{
			SetParamJS("data-source", m.ID),
			SetParamJS("region-type", "Predefined region"),
			SetParamJS("region", regLabel),
			SetParamJS("statistic", "RMSE"),
			SetParamJS("variable", varLabel),
			SetParamJS("dieoff-type", "Dieoff"),
			SetDateRangeJS("curve-dates", uaDates),
		}, "\n")

		if err := chromedp.Do(tabCtx,
			chromedp.Evaluate[chromedp.Void](fmt.Sprintf("(() => { %s })()", js)),
		); err != nil {
			return err
		}
		time.Sleep(150 * time.Millisecond)
		_ = chromedp.Do(tabCtx, chromedp.Click("#add"))
		time.Sleep(150 * time.Millisecond)
	}

	// 2. Add Bias curves
	for _, m := range models {
		js := strings.Join([]string{
			SetParamJS("data-source", m.ID),
			SetParamJS("region-type", "Predefined region"),
			SetParamJS("region", regLabel),
			SetParamJS("statistic", "Bias (Model - Obs)"),
			SetParamJS("variable", varLabel),
			SetParamJS("dieoff-type", "Dieoff"),
			SetDateRangeJS("curve-dates", uaDates),
		}, "\n")

		if err := chromedp.Do(tabCtx,
			chromedp.Evaluate[chromedp.Void](fmt.Sprintf("(() => { %s })()", js)),
		); err != nil {
			return err
		}
		time.Sleep(150 * time.Millisecond)
		_ = chromedp.Do(tabCtx, chromedp.Click("#add"))
		time.Sleep(150 * time.Millisecond)
	}

	return c.plotAndExportStyledChart(tabCtx, outPath, colorMap, models, 1761, 857, true)
}

// UAProfileConfig defines vertical profile configurations.
type UAProfileConfig struct {
	Fhr      string
	VarLabel string
	VarTag   string
}

// BuildUAProfileConfigs constructs vertical profile configurations for given forecast leads.
func BuildUAProfileConfigs(leads []string) []UAProfileConfig {
	sortedLeads := SortLeadHours(leads)
	if len(sortedLeads) == 0 {
		return nil
	}
	var configs []UAProfileConfig
	for _, fhr := range sortedLeads {
		configs = append(configs,
			UAProfileConfig{Fhr: fhr, VarLabel: "Temperature", VarTag: "temp"},
			UAProfileConfig{Fhr: fhr, VarLabel: "Wind", VarTag: "wind"},
			UAProfileConfig{Fhr: fhr, VarLabel: "RHobT", VarTag: "rh"},
		)
	}
	return configs
}

// FetchUpperAirProfiles retrieves vertical profile verification against RAOBs across lead hours.
func (c *Client) FetchUpperAirProfiles(
	ctx context.Context,
	models []Model,
	uaDates string,
	colorMap map[string]string,
	outDir string,
	regions []string,
	leads []string,
	forceFetch bool,
	onProgress func(current, total int, message string),
) error {
	if len(regions) == 0 {
		regions = []string{"all"}
	}

	validModels, err := c.CheckAvailableModels(ctx, "https://gsl.noaa.gov/mats/upperair", models, CheckOptions{
		Dates: uaDates,
	})
	if err != nil {
		if isCanceled(ctx, err) {
			return context.Canceled
		}
		if errors.Is(err, ErrAuthRequired) {
			return err
		}
		c.Log("  [UPPER AIR PROFILE NOTICE] Failed to connect to MATS UpperAir: %v. Gracefully skipping.\n", err)
		return nil
	}
	if len(validModels) == 0 {
		c.Log("  [UPPER AIR WARNING] None of the requested models exist in MATS UpperAir database. Skipping.\n")
		return nil
	}

	configs := BuildUAProfileConfigs(leads)
	if len(configs) == 0 {
		c.Log("  [UPPER AIR PROFILE NOTICE] No forecast lead hours selected. Skipping Upper Air Profiles.\n")
		return nil
	}
	totalSteps := len(regions) * len(configs)
	currentStep := 0

	for _, reg := range regions {
		regTag := ""
		if reg != "all" {
			regTag = "_" + reg
		}
		regLabel := UpperAirRegionLabels[reg]
		if regLabel == "" {
			regLabel = "HRRR domain"
		}

		for _, cfg := range configs {
			if err := ctx.Err(); err != nil {
				return err
			}
			currentStep++
			fn := fmt.Sprintf("ua_prof_%sh_%s%s.png", cfg.Fhr, cfg.VarTag, regTag)
			outPath := filepath.Join(outDir, fn)

			if onProgress != nil {
				onProgress(currentStep, totalSteps, fmt.Sprintf("Upper Air Profile %sh (%s): %s", cfg.Fhr, reg, cfg.VarLabel))
			}

			if forceFetch || !isFileValid(outPath) {
				if err := c.fetchChartWithModels(ctx, fn, outPath, "UPPER AIR WARNING", validModels, func(active []Model, targetPath string) error {
					return c.fetchSingleUAProfile(active, uaDates, colorMap, regLabel, cfg, targetPath)
				}); err != nil {
					return err
				}
			} else {
				c.Log("  [CACHE HIT] Using cached: %s\n", fn)
			}
		}
	}

	return nil
}

func (c *Client) fetchSingleUAProfile(
	models []Model,
	uaDates string,
	colorMap map[string]string,
	regLabel string,
	cfg UAProfileConfig,
	outPath string,
) error {
	tabCtx, cancel := c.session.NewTab(75 * time.Second)
	defer cancel()

	if err := c.OpenMATSPage(tabCtx, "https://gsl.noaa.gov/mats/upperair"); err != nil {
		return fmt.Errorf("failed to open MATS UpperAir page: %w", err)
	}
	if err := chromedp.Do(tabCtx, chromedp.SetValue("#plotTypes-selector", "Profile")); err != nil {
		return fmt.Errorf("failed to select Profile: %w", err)
	}

	time.Sleep(600 * time.Millisecond)

	// 1. RMSE
	for _, m := range models {
		js := strings.Join([]string{
			SetParamJS("data-source", m.ID),
			SetParamJS("region-type", "Predefined region"),
			SetParamJS("region", regLabel),
			SetParamJS("statistic", "RMSE"),
			SetParamJS("variable", cfg.VarLabel),
			SetParamJS("forecast-length", cfg.Fhr),
			SetDateRangeJS("curve-dates", uaDates),
		}, "\n")

		if err := chromedp.Do(tabCtx,
			chromedp.Evaluate[chromedp.Void](fmt.Sprintf("(() => { %s })()", js)),
		); err != nil {
			return err
		}
		time.Sleep(150 * time.Millisecond)
		_ = chromedp.Do(tabCtx, chromedp.Click("#add"))
		time.Sleep(150 * time.Millisecond)
	}

	// 2. Bias
	for _, m := range models {
		js := strings.Join([]string{
			SetParamJS("data-source", m.ID),
			SetParamJS("region-type", "Predefined region"),
			SetParamJS("region", regLabel),
			SetParamJS("statistic", "Bias (Model - Obs)"),
			SetParamJS("variable", cfg.VarLabel),
			SetParamJS("forecast-length", cfg.Fhr),
			SetDateRangeJS("curve-dates", uaDates),
		}, "\n")

		if err := chromedp.Do(tabCtx,
			chromedp.Evaluate[chromedp.Void](fmt.Sprintf("(() => { %s })()", js)),
		); err != nil {
			return err
		}
		time.Sleep(150 * time.Millisecond)
		_ = chromedp.Do(tabCtx, chromedp.Click("#add"))
		time.Sleep(150 * time.Millisecond)
	}

	return c.plotAndExportStyledChart(tabCtx, outPath, colorMap, models, 900, 900, true)
}

// FetchUpperAirAMDAR queries aircraft AMDAR observations for both Dieoff and Profiles.
func (c *Client) FetchUpperAirAMDAR(
	ctx context.Context,
	models []Model,
	uaDates string,
	colorMap map[string]string,
	outDir string,
	leads []string,
	forceFetch bool,
	onProgress func(current, total int, message string),
) error {
	validModels, err := c.CheckAvailableModels(ctx, "https://gsl.noaa.gov/mats/upperair", models, CheckOptions{
		Database: "AMDAR (Traditional)",
		Dates:    uaDates,
	})
	if err != nil {
		if isCanceled(ctx, err) {
			return context.Canceled
		}
		if errors.Is(err, ErrAuthRequired) {
			return err
		}
		c.Log("  [AMDAR NOTICE] Could not query AMDAR database: %v. Gracefully skipping.\n", err)
		return nil
	}
	if len(validModels) == 0 {
		c.Log("  [AMDAR WARNING] None of the requested models exist in MATS AMDAR database. Skipping.\n")
		return nil
	}

	amdarDieoffVars := []UADieoffVar{
		{MATSLabel: "Temperature", Tag: "temp"},
		{MATSLabel: "Wind", Tag: "wind"},
		{MATSLabel: "RH", Tag: "rh"},
	}

	sortedLeads := SortLeadHours(leads)
	var amdarProfConfigs []UAProfileConfig
	for _, fhr := range sortedLeads {
		amdarProfConfigs = append(amdarProfConfigs,
			UAProfileConfig{Fhr: fhr, VarLabel: "Temperature", VarTag: "temp"},
			UAProfileConfig{Fhr: fhr, VarLabel: "Wind", VarTag: "wind"},
			UAProfileConfig{Fhr: fhr, VarLabel: "RH", VarTag: "rh"},
		)
	}

	totalSteps := len(amdarDieoffVars) + len(amdarProfConfigs)
	currentStep := 0

	// 1. AMDAR Dieoff
	for _, v := range amdarDieoffVars {
		if err := ctx.Err(); err != nil {
			return err
		}
		currentStep++
		fn := fmt.Sprintf("amdar_dieoff_%s.png", v.Tag)
		outPath := filepath.Join(outDir, fn)

		if onProgress != nil {
			onProgress(currentStep, totalSteps, fmt.Sprintf("AMDAR Dieoff: %s", v.MATSLabel))
		}

		if forceFetch || !isFileValid(outPath) {
			if err := c.fetchChartWithModels(ctx, fn, outPath, "AMDAR WARNING", validModels, func(active []Model, targetPath string) error {
				return c.fetchSingleAMDARDieoff(active, uaDates, colorMap, v.MATSLabel, targetPath)
			}); err != nil {
				return err
			}
		} else {
			c.Log("  [CACHE HIT] Using cached: %s\n", fn)
		}
	}

	// 2. AMDAR Profiles
	for _, cfg := range amdarProfConfigs {
		if err := ctx.Err(); err != nil {
			return err
		}
		currentStep++
		fn := fmt.Sprintf("amdar_prof_%sh_%s.png", cfg.Fhr, cfg.VarTag)
		outPath := filepath.Join(outDir, fn)

		if onProgress != nil {
			onProgress(currentStep, totalSteps, fmt.Sprintf("AMDAR Profile %sh: %s", cfg.Fhr, cfg.VarLabel))
		}

		if forceFetch || !isFileValid(outPath) {
			if err := c.fetchChartWithModels(ctx, fn, outPath, "AMDAR WARNING", validModels, func(active []Model, targetPath string) error {
				return c.fetchSingleAMDARProfile(active, uaDates, colorMap, cfg, targetPath)
			}); err != nil {
				return err
			}
		} else {
			c.Log("  [CACHE HIT] Using cached: %s\n", fn)
		}
	}

	return nil
}

func (c *Client) fetchSingleAMDARDieoff(
	models []Model,
	uaDates string,
	colorMap map[string]string,
	varLabel string,
	outPath string,
) error {
	tabCtx, cancel := c.session.NewTab(75 * time.Second)
	defer cancel()

	if err := c.OpenMATSPage(tabCtx, "https://gsl.noaa.gov/mats/upperair"); err != nil {
		return fmt.Errorf("failed to open MATS UpperAir page: %w", err)
	}
	if err := chromedp.Do(tabCtx, chromedp.SetValue("#plotTypes-selector", "Dieoff")); err != nil {
		return fmt.Errorf("failed to select Dieoff: %w", err)
	}

	time.Sleep(600 * time.Millisecond)

	_ = chromedp.Do(tabCtx, chromedp.Evaluate[chromedp.Void](fmt.Sprintf("(() => { %s })()", SetParamJS("database", "AMDAR (Traditional)"))))
	time.Sleep(1000 * time.Millisecond)

	// RMSE
	for _, m := range models {
		js := strings.Join([]string{
			SetParamJS("database", "AMDAR (Traditional)"),
			SetParamJS("data-source", m.ID),
			SetParamJS("region", "Full model domain"),
			SetParamJS("statistic", "RMSE"),
			SetParamJS("variable", varLabel),
			SetParamJS("dieoff-type", "Dieoff"),
			SetDateRangeJS("curve-dates", uaDates),
		}, "\n")

		if err := chromedp.Do(tabCtx,
			chromedp.Evaluate[chromedp.Void](fmt.Sprintf("(() => { %s })()", js)),
		); err != nil {
			return err
		}
		time.Sleep(150 * time.Millisecond)
		_ = chromedp.Do(tabCtx, chromedp.Click("#add"))
		time.Sleep(150 * time.Millisecond)
	}

	// Bias
	for _, m := range models {
		js := strings.Join([]string{
			SetParamJS("database", "AMDAR (Traditional)"),
			SetParamJS("data-source", m.ID),
			SetParamJS("region", "Full model domain"),
			SetParamJS("statistic", "Bias (Model - Obs)"),
			SetParamJS("variable", varLabel),
			SetParamJS("dieoff-type", "Dieoff"),
			SetDateRangeJS("curve-dates", uaDates),
		}, "\n")

		if err := chromedp.Do(tabCtx,
			chromedp.Evaluate[chromedp.Void](fmt.Sprintf("(() => { %s })()", js)),
		); err != nil {
			return err
		}
		time.Sleep(150 * time.Millisecond)
		_ = chromedp.Do(tabCtx, chromedp.Click("#add"))
		time.Sleep(150 * time.Millisecond)
	}

	return c.plotAndExportStyledChart(tabCtx, outPath, colorMap, models, 1761, 857, true)
}

func (c *Client) fetchSingleAMDARProfile(
	models []Model,
	uaDates string,
	colorMap map[string]string,
	cfg UAProfileConfig,
	outPath string,
) error {
	tabCtx, cancel := c.session.NewTab(75 * time.Second)
	defer cancel()

	if err := c.OpenMATSPage(tabCtx, "https://gsl.noaa.gov/mats/upperair"); err != nil {
		return fmt.Errorf("failed to open MATS UpperAir page: %w", err)
	}
	if err := chromedp.Do(tabCtx, chromedp.SetValue("#plotTypes-selector", "Profile")); err != nil {
		return fmt.Errorf("failed to select Profile: %w", err)
	}

	time.Sleep(600 * time.Millisecond)

	_ = chromedp.Do(tabCtx, chromedp.Evaluate[chromedp.Void](fmt.Sprintf("(() => { %s })()", SetParamJS("database", "AMDAR (Traditional)"))))
	time.Sleep(1000 * time.Millisecond)

	// RMSE
	for _, m := range models {
		js := strings.Join([]string{
			SetParamJS("database", "AMDAR (Traditional)"),
			SetParamJS("data-source", m.ID),
			SetParamJS("region", "Full model domain"),
			SetParamJS("statistic", "RMSE"),
			SetParamJS("variable", cfg.VarLabel),
			SetParamJS("forecast-length", cfg.Fhr),
			SetDateRangeJS("curve-dates", uaDates),
		}, "\n")

		if err := chromedp.Do(tabCtx,
			chromedp.Evaluate[chromedp.Void](fmt.Sprintf("(() => { %s })()", js)),
		); err != nil {
			return err
		}
		time.Sleep(150 * time.Millisecond)
		_ = chromedp.Do(tabCtx, chromedp.Click("#add"))
		time.Sleep(150 * time.Millisecond)
	}

	// Bias
	for _, m := range models {
		js := strings.Join([]string{
			SetParamJS("database", "AMDAR (Traditional)"),
			SetParamJS("data-source", m.ID),
			SetParamJS("region", "Full model domain"),
			SetParamJS("statistic", "Bias (Model - Obs)"),
			SetParamJS("variable", cfg.VarLabel),
			SetParamJS("forecast-length", cfg.Fhr),
			SetDateRangeJS("curve-dates", uaDates),
		}, "\n")

		if err := chromedp.Do(tabCtx,
			chromedp.Evaluate[chromedp.Void](fmt.Sprintf("(() => { %s })()", js)),
		); err != nil {
			return err
		}
		time.Sleep(150 * time.Millisecond)
		_ = chromedp.Do(tabCtx, chromedp.Click("#add"))
		time.Sleep(150 * time.Millisecond)
	}

	return c.plotAndExportStyledChart(tabCtx, outPath, colorMap, models, 900, 900, true)
}
