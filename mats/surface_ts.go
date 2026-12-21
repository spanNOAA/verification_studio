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

// SurfaceTSConfig defines a specific surface time series verification slice.
type SurfaceTSConfig struct {
	Fhr      string
	Stat     string
	StatTag  string
	VarLabel string
	VarTag   string
}

// SurfaceTSVar defines an evaluated surface meteorological variable.
type SurfaceTSVar struct {
	VarLabel string
	VarTag   string
}

// SurfaceTSVars defines the standard surface meteorology variables for diurnal cycles.
var SurfaceTSVars = []SurfaceTSVar{
	{VarLabel: "Temperature at 2m (°C)", VarTag: "t2m"},
	{VarLabel: "Dewpoint at 2m (°C)", VarTag: "td2m"},
	{VarLabel: "Wind Speed at 10m (m/s)", VarTag: "wind10m"},
}

// SurfaceTSStat defines an evaluated statistical metric.
type SurfaceTSStat struct {
	Stat    string
	StatTag string
}

// SurfaceTSStats defines standard time series statistical metrics.
var SurfaceTSStats = []SurfaceTSStat{
	{Stat: "RMSE", StatTag: "rmse"},
	{Stat: "Bias (Model - Obs)", StatTag: "bias"},
}

// BuildSurfaceTSConfigs builds time series configurations for the requested forecast lead hours.
func BuildSurfaceTSConfigs(leads []string) []SurfaceTSConfig {
	sortedLeads := SortLeadHours(leads)
	if len(sortedLeads) == 0 {
		return nil
	}
	var configs []SurfaceTSConfig
	for _, fhr := range sortedLeads {
		for _, st := range SurfaceTSStats {
			for _, v := range SurfaceTSVars {
				configs = append(configs, SurfaceTSConfig{
					Fhr:      fhr,
					Stat:     st.Stat,
					StatTag:  st.StatTag,
					VarLabel: v.VarLabel,
					VarTag:   v.VarTag,
				})
			}
		}
	}
	return configs
}

// FetchSurfaceTimeSeries retrieves diurnal time series verification charts across regions and lead hours.
func (c *Client) FetchSurfaceTimeSeries(
	ctx context.Context,
	models []Model,
	sfcDates string,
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

	validModels, err := c.CheckAvailableModels(ctx, "https://gsl.noaa.gov/mats/surface", models, CheckOptions{
		Dates: sfcDates,
	})
	if err != nil {
		if isCanceled(ctx, err) {
			return context.Canceled
		}
		if errors.Is(err, ErrAuthRequired) {
			return err
		}
		c.Log("  [SURFACE TS WARNING] Failed to connect to MATS Surface: %v. Gracefully skipping.\n", err)
		return nil
	}
	if len(validModels) == 0 {
		c.Log("  [SURFACE TS WARNING] None of the requested models exist in MATS Surface database. Skipping.\n")
		return nil
	}

	configs := BuildSurfaceTSConfigs(leads)
	if len(configs) == 0 {
		c.Log("  [SURFACE TS NOTICE] No forecast lead hours selected. Skipping Surface Time Series.\n")
		return nil
	}
	totalSteps := len(regions) * len(configs)
	currentStep := 0

	for _, reg := range regions {
		regTag := ""
		if reg != "all" {
			regTag = "_" + reg
		}
		regLabel := SurfaceRegionLabels[reg]
		if regLabel == "" {
			regLabel = "All HRRR domain"
		}

		for _, cfg := range configs {
			if err := ctx.Err(); err != nil {
				return err
			}
			currentStep++
			fn := fmt.Sprintf("sfc_ts_%sh_%s_%s%s.png", cfg.Fhr, cfg.StatTag, cfg.VarTag, regTag)
			outPath := filepath.Join(outDir, fn)

			if onProgress != nil {
				onProgress(currentStep, totalSteps, fmt.Sprintf("Surface TS %sh %s (%s): %s", cfg.Fhr, cfg.StatTag, reg, cfg.VarTag))
			}

			if !forceFetch && isFileValid(outPath) {
				c.Log("  [CACHE HIT] Using cached: %s\n", fn)
				continue
			}

			if err := c.fetchChartWithModels(ctx, fn, outPath, "SURFACE TS WARNING", validModels, func(active []Model, targetPath string) error {
				return c.fetchSingleSurfaceTimeSeries(active, sfcDates, colorMap, regLabel, cfg, targetPath)
			}); err != nil {
				return err
			}
		}
	}

	return nil
}

func (c *Client) fetchSingleSurfaceTimeSeries(
	models []Model,
	sfcDates string,
	colorMap map[string]string,
	regLabel string,
	cfg SurfaceTSConfig,
	outPath string,
) error {
	tabCtx, cancel := c.session.NewTab(75 * time.Second)
	defer cancel()

	if err := c.OpenMATSPage(tabCtx, "https://gsl.noaa.gov/mats/surface"); err != nil {
		return fmt.Errorf("failed to open MATS surface page: %w", err)
	}
	if err := chromedp.Do(tabCtx, chromedp.SetValue("#plotTypes-selector", "TimeSeries")); err != nil {
		return fmt.Errorf("failed to select TimeSeries: %w", err)
	}

	time.Sleep(600 * time.Millisecond)

	for _, m := range models {
		js := strings.Join([]string{
			SetParamJS("data-source", m.ID),
			SetParamJS("region-type", "Predefined region"),
			SetParamJS("region", regLabel),
			SetParamJS("statistic", cfg.Stat),
			SetParamJS("variable", cfg.VarLabel),
			SetParamJS("forecast-length", cfg.Fhr),
			SetParamJS("truth", "METAR"),
			SetDateRangeJS("dates", sfcDates),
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

	if err := c.SetTimeSeriesDates(tabCtx, sfcDates); err != nil {
		return err
	}
	return c.plotAndExportStyledChart(tabCtx, outPath, colorMap, models, 1761, 857, false)
}
