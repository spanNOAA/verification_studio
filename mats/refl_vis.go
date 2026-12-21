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

type thresholdSpec struct {
	MATSValue string
	Tag       string
	Label     string
}

// --------------------------------------------------------------------------
// Composite Reflectivity
// --------------------------------------------------------------------------

var radarThresholds = []thresholdSpec{
	{MATSValue: "15 (reflectivity >= 15 dBZ)", Tag: "15dbz", Label: "15 dBZ"},
	{MATSValue: "25 (reflectivity >= 25 dBZ)", Tag: "25dbz", Label: "25 dBZ"},
	{MATSValue: "35 (reflectivity >= 35 dBZ)", Tag: "35dbz", Label: "35 dBZ"},
}

// fetchThresholdSuite runs Dieoff + TimeSeries CSI/Bias fetches uniformly for Radar, Ceiling, and Visibility.
func (c *Client) fetchThresholdSuite(
	ctx context.Context,
	models []Model,
	dates string,
	colorMap map[string]string,
	outDir string,
	regions []string,
	leads []string,
	forceFetch bool,
	pageURL, variable, warnPrefix, filePrefix, titlePrefix, defaultRegLabel string,
	regLabels map[string]string,
	thresholds []thresholdSpec,
	onProgress func(current, total int, message string),
	fetchChart func(plotType, regLabel, threshStr, stat, fhr, dates string, colorMap map[string]string, models []Model, outPath string) error,
) error {
	if len(regions) == 0 {
		regions = []string{"all"}
	}

	validModels, err := c.CheckAvailableModels(ctx, pageURL, models, CheckOptions{
		Variable: variable,
		Dates:    dates,
	})
	if err != nil {
		if isCanceled(ctx, err) {
			return context.Canceled
		}
		if errors.Is(err, ErrAuthRequired) {
			return err
		}
		c.Log("  [%s] Failed to connect/query MATS %s: %v. Skipping.\n", warnPrefix, titlePrefix, err)
		return nil
	}
	if len(validModels) == 0 {
		c.Log("  [%s] None of the requested models exist in MATS %s database. Skipping.\n", warnPrefix, titlePrefix)
		return nil
	}

	sortedLeads := SortLeadHours(leads)
	totalSteps := len(regions) * (len(thresholds)*2 + len(sortedLeads)*len(thresholds)*2)
	currentStep := 0

	stats := []struct {
		Tag       string
		Short     string
		MATSValue string
	}{
		{"csi", "CSI", "CSI (Critical Success Index)"},
		{"bias", "Bias", "Bias (Forecast / Actual)"},
	}

	runItem := func(fn, progressMsg, plotType, regLabel, threshVal, statVal, fhr string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		currentStep++
		outPath := filepath.Join(outDir, fn)
		if onProgress != nil {
			onProgress(currentStep, totalSteps, progressMsg)
		}
		if !forceFetch && isFileValid(outPath) {
			c.Log("  [CACHE HIT] Using cached: %s\n", fn)
			return nil
		}
		return c.fetchChartWithModels(ctx, fn, outPath, warnPrefix, validModels, func(active []Model, targetPath string) error {
			return fetchChart(plotType, regLabel, threshVal, statVal, fhr, dates, colorMap, active, targetPath)
		})
	}

	for _, reg := range regions {
		regTag := ""
		if reg != "all" {
			regTag = "_" + reg
		}
		regLabel := regLabels[reg]
		if regLabel == "" {
			regLabel = defaultRegLabel
		}

		// 1. Dieoff: CSI & Bias
		for _, th := range thresholds {
			for _, st := range stats {
				fn := fmt.Sprintf("%s_dieoff_%s_%s%s.png", filePrefix, st.Tag, th.Tag, regTag)
				msg := fmt.Sprintf("%s %s Dieoff (%s): %s", titlePrefix, st.Short, reg, th.Label)
				if err := runItem(fn, msg, "Dieoff", regLabel, th.MATSValue, st.MATSValue, ""); err != nil {
					return err
				}
			}
		}

		// 2. Time Series across requested leads: CSI & Bias
		for _, fhr := range sortedLeads {
			for _, th := range thresholds {
				for _, st := range stats {
					fn := fmt.Sprintf("%s_ts_%sh_%s_%s%s.png", filePrefix, fhr, st.Tag, th.Tag, regTag)
					msg := fmt.Sprintf("%s %sh TS %s (%s): %s", titlePrefix, fhr, st.Short, reg, th.Label)
					if err := runItem(fn, msg, "TimeSeries", regLabel, th.MATSValue, st.MATSValue, fhr); err != nil {
						return err
					}
				}
			}
		}
	}

	return nil
}

// FetchReflectivity retrieves radar composite reflectivity verification (Dieoff & TS across lead hours).
func (c *Client) FetchReflectivity(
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
	return c.fetchThresholdSuite(
		ctx, models, sfcDates, colorMap, outDir, regions, leads, forceFetch,
		"https://gsl.noaa.gov/mats/radar", "Composite Reflectivity", "RADAR WARNING", "ref", "Radar", "Continental US",
		RadarRegionLabels, radarThresholds, onProgress, c.fetchSingleRadarChart,
	)
}

func (c *Client) fetchSingleRadarChart(
	plotType, regLabel, threshStr, stat, fhr, sfcDates string,
	colorMap map[string]string,
	models []Model,
	outPath string,
) error {
	tabCtx, cancel := c.session.NewTab(75 * time.Second)
	defer cancel()

	if err := c.OpenMATSPage(tabCtx, "https://gsl.noaa.gov/mats/radar"); err != nil {
		return fmt.Errorf("failed to open MATS radar page: %w", err)
	}
	if err := chromedp.Do(tabCtx, chromedp.SetValue("#plotTypes-selector", plotType)); err != nil {
		return fmt.Errorf("failed to select %s: %w", plotType, err)
	}

	time.Sleep(600 * time.Millisecond)

	_ = chromedp.Do(tabCtx, chromedp.Evaluate[chromedp.Void](fmt.Sprintf("(() => { %s })()", SetParamJS("variable", "Composite Reflectivity"))))
	time.Sleep(600 * time.Millisecond)

	for _, m := range models {
		dateParam := "curve-dates"
		if plotType == "TimeSeries" {
			dateParam = "dates"
		}
		params := []string{
			SetParamJS("data-source", m.ID),
			SetParamJS("scale", "3 km grid"),
			SetParamJS("region", regLabel),
			SetParamJS("variable", "Composite Reflectivity"),
			SetParamJS("threshold", threshStr),
			SetParamJS("statistic", stat),
			SetDateRangeJS(dateParam, sfcDates),
		}
		if plotType == "Dieoff" {
			params = append(params, SetParamJS("dieoff-type", "Dieoff"))
		} else if plotType == "TimeSeries" {
			params = append(params, SetParamJS("forecast-length", fhr))
		}

		if err := chromedp.Do(tabCtx,
			chromedp.Evaluate[chromedp.Void](fmt.Sprintf("(() => { %s })()", strings.Join(params, "\n"))),
		); err != nil {
			return err
		}
		time.Sleep(150 * time.Millisecond)
		_ = chromedp.Do(tabCtx, chromedp.Click("#add"))
		time.Sleep(150 * time.Millisecond)
	}

	if plotType == "TimeSeries" {
		if err := c.SetTimeSeriesDates(tabCtx, sfcDates); err != nil {
			return err
		}
	}
	return c.plotAndExportStyledChart(tabCtx, outPath, colorMap, models, 1761, 857, plotType != "TimeSeries")
}

// --------------------------------------------------------------------------
// Cloud Ceiling
// --------------------------------------------------------------------------

var ceilingThresholds = []thresholdSpec{
	{MATSValue: "500 (ceiling <500 ft)", Tag: "500ft", Label: "500ft"},
	{MATSValue: "1000 (ceiling <1000 ft)", Tag: "1000ft", Label: "1000ft"},
	{MATSValue: "3000 (ceiling <3000 ft)", Tag: "3000ft", Label: "3000ft"},
}

// FetchCeiling retrieves cloud ceiling verification (Dieoff & TS across lead hours).
func (c *Client) FetchCeiling(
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
	return c.fetchThresholdSuite(
		ctx, models, sfcDates, colorMap, outDir, regions, leads, forceFetch,
		"https://gsl.noaa.gov/mats/ceil-vis", "Ceiling", "CEILING WARNING", "ceil", "Ceiling", "All HRRR domain",
		CeilVisRegionLabels, ceilingThresholds, onProgress,
		func(plotType, regLabel, threshStr, stat, fhr, dates string, colorMap map[string]string, models []Model, outPath string) error {
			return c.fetchSingleCeilVisChart(plotType, "Ceiling", regLabel, threshStr, stat, fhr, dates, colorMap, models, outPath)
		},
	)
}

// --------------------------------------------------------------------------
// Visibility
// --------------------------------------------------------------------------

var visThresholds = []thresholdSpec{
	{MATSValue: "1 (visibility < 1 mi)", Tag: "1mi", Label: "1mi"},
	{MATSValue: "3 (visibility < 3 mi)", Tag: "3mi", Label: "3mi"},
	{MATSValue: "5 (visibility < 5 mi)", Tag: "5mi", Label: "5mi"},
}

// FetchVisibility retrieves visibility verification (Dieoff & TS across lead hours).
func (c *Client) FetchVisibility(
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
	return c.fetchThresholdSuite(
		ctx, models, sfcDates, colorMap, outDir, regions, leads, forceFetch,
		"https://gsl.noaa.gov/mats/ceil-vis", "Visibility", "VISIBILITY WARNING", "vis", "Visibility", "All HRRR domain",
		CeilVisRegionLabels, visThresholds, onProgress,
		func(plotType, regLabel, threshStr, stat, fhr, dates string, colorMap map[string]string, models []Model, outPath string) error {
			return c.fetchSingleCeilVisChart(plotType, "Visibility", regLabel, threshStr, stat, fhr, dates, colorMap, models, outPath)
		},
	)
}

func (c *Client) fetchSingleCeilVisChart(
	plotType, variable, regLabel, threshStr, stat, fhr, sfcDates string,
	colorMap map[string]string,
	models []Model,
	outPath string,
) error {
	tabCtx, cancel := c.session.NewTab(75 * time.Second)
	defer cancel()

	if err := c.OpenMATSPage(tabCtx, "https://gsl.noaa.gov/mats/ceil-vis"); err != nil {
		return fmt.Errorf("failed to open MATS ceil-vis page: %w", err)
	}
	if err := chromedp.Do(tabCtx, chromedp.SetValue("#plotTypes-selector", plotType)); err != nil {
		return fmt.Errorf("failed to select %s: %w", plotType, err)
	}

	time.Sleep(600 * time.Millisecond)

	_ = chromedp.Do(tabCtx, chromedp.Evaluate[chromedp.Void](fmt.Sprintf("(() => { %s })()", SetParamJS("variable", variable))))
	time.Sleep(600 * time.Millisecond)

	for _, m := range models {
		dateParam := "curve-dates"
		if plotType == "TimeSeries" {
			dateParam = "dates"
		}
		params := []string{
			SetParamJS("data-source", m.ID),
			SetParamJS("region-type", "Predefined region"),
			SetParamJS("region", regLabel),
			SetParamJS("variable", variable),
			SetParamJS("threshold", threshStr),
			SetParamJS("statistic", stat),
			SetDateRangeJS(dateParam, sfcDates),
		}
		if plotType == "Dieoff" {
			params = append(params, SetParamJS("dieoff-type", "Dieoff"))
		} else if plotType == "TimeSeries" {
			params = append(params, SetParamJS("forecast-length", fhr))
		}

		if err := chromedp.Do(tabCtx,
			chromedp.Evaluate[chromedp.Void](fmt.Sprintf("(() => { %s })()", strings.Join(params, "\n"))),
		); err != nil {
			return err
		}
		time.Sleep(150 * time.Millisecond)
		_ = chromedp.Do(tabCtx, chromedp.Click("#add"))
		time.Sleep(150 * time.Millisecond)
	}

	if plotType == "TimeSeries" {
		if err := c.SetTimeSeriesDates(tabCtx, sfcDates); err != nil {
			return err
		}
	}
	return c.plotAndExportStyledChart(tabCtx, outPath, colorMap, models, 1761, 857, plotType != "TimeSeries")
}
