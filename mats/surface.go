package mats

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
)

// SurfaceVar describes an evaluated 2m or 10m surface meteorology variable.
type SurfaceVar struct {
	MATSLabel string
	Tag       string
}

var SurfaceVars = []SurfaceVar{
	{MATSLabel: "Temperature at 2m (°C)", Tag: "t2m"},
	{MATSLabel: "Dewpoint at 2m (°C)", Tag: "td2m"},
	{MATSLabel: "Wind Speed at 10m (m/s)", Tag: "wind10m"},
}

// FetchSurfaceDieoff retrieves all surface dieoff verification charts across the specified regions.
func (c *Client) FetchSurfaceDieoff(
	ctx context.Context,
	models []Model,
	sfcDates string,
	colorMap map[string]string,
	outDir string,
	regions []string,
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
		c.Log("  [SURFACE WARNING] Failed to connect to MATS Surface: %v. Gracefully skipping.\n", err)
		return nil
	}
	if len(validModels) == 0 {
		c.Log("  [SURFACE WARNING] None of the requested models exist in MATS Surface database. Skipping.\n")
		return nil
	}

	totalSteps := len(regions) * len(SurfaceVars)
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

		for _, v := range SurfaceVars {
			if err := ctx.Err(); err != nil {
				return err
			}
			currentStep++
			fn := fmt.Sprintf("surface_dieoff_%s%s.png", v.Tag, regTag)
			outPath := filepath.Join(outDir, fn)

			if onProgress != nil {
				onProgress(currentStep, totalSteps, fmt.Sprintf("Surface Dieoff (%s): %s", reg, v.MATSLabel))
			}

			if !forceFetch && isFileValid(outPath) {
				c.Log("  [CACHE HIT] Using cached: %s\n", fn)
				continue
			}

			if err := c.fetchChartWithModels(ctx, fn, outPath, "SURFACE WARNING", validModels, func(active []Model, targetPath string) error {
				return c.fetchSingleSurfaceDieoff(active, sfcDates, colorMap, regLabel, v.MATSLabel, targetPath)
			}); err != nil {
				return err
			}
		}
	}

	return nil
}

func (c *Client) fetchSingleSurfaceDieoff(
	models []Model,
	sfcDates string,
	colorMap map[string]string,
	regLabel string,
	varLabel string,
	outPath string,
) error {
	tabCtx, cancel := c.session.NewTab(75 * time.Second)
	defer cancel()

	// 1. Navigate and set Plot Type to Dieoff
	if err := c.OpenMATSPage(tabCtx, "https://gsl.noaa.gov/mats/surface"); err != nil {
		return fmt.Errorf("failed to open MATS surface page: %w", err)
	}
	if err := chromedp.Do(tabCtx, chromedp.SetValue("#plotTypes-selector", "Dieoff")); err != nil {
		return fmt.Errorf("failed to select Dieoff: %w", err)
	}

	time.Sleep(600 * time.Millisecond)

	// 2. Add RMSE curves
	for _, m := range models {
		js := strings.Join([]string{
			SetParamJS("data-source", m.ID),
			SetParamJS("region-type", "Predefined region"),
			SetParamJS("region", regLabel),
			SetParamJS("statistic", "RMSE"),
			SetParamJS("variable", varLabel),
			SetParamJS("dieoff-type", "Dieoff"),
			SetParamJS("truth", "METAR"),
			SetDateRangeJS("curve-dates", sfcDates),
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

	// 3. Add Bias curves
	for _, m := range models {
		js := strings.Join([]string{
			SetParamJS("data-source", m.ID),
			SetParamJS("region-type", "Predefined region"),
			SetParamJS("region", regLabel),
			SetParamJS("statistic", "Bias (Model - Obs)"),
			SetParamJS("variable", varLabel),
			SetParamJS("dieoff-type", "Dieoff"),
			SetParamJS("truth", "METAR"),
			SetDateRangeJS("curve-dates", sfcDates),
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

	// 4. Plot, wait for rendering, and export styled chart
	return c.plotAndExportStyledChart(tabCtx, outPath, colorMap, models, 1761, 857, true)
}

func isFileValid(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	return info.Size() > 1000
}
