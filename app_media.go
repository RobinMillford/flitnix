package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/itsyamin/flitnix/internal/events"
	"github.com/itsyamin/flitnix/internal/media"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

func (a *App) initMediaManager() {
	var tempDir string
	if a.dataDir != "" {
		tempDir = filepath.Join(a.dataDir, "media_tmp")
	}
	a.mediaMgr = media.NewManager(tempDir)
	a.mediaTempMap = make(map[string]string)
}

// GetMediaCapabilities returns real host support for image, HEIC, and video optimization.
func (a *App) GetMediaCapabilities() media.Capabilities {
	if a.mediaMgr == nil {
		return media.ProbeCapabilities()
	}
	return a.mediaMgr.Capabilities()
}

// PickMediaFilesForOptimization opens a file picker for consent-based media optimization.
func (a *App) PickMediaFilesForOptimization() ([]string, error) {
	if a.ctx == nil {
		return []string{}, nil
	}
	paths, err := runtime.OpenMultipleFilesDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "Choose media files to inspect or optimize",
	})
	if err != nil || len(paths) == 0 {
		return []string{}, nil
	}
	return paths, nil
}

// EstimateMediaOptimization computes expected size savings, output format/resolution,
// quality/metadata loss warnings, and host limitations without altering any files.
func (a *App) EstimateMediaOptimization(paths []string, preset string) media.EstimateSummary {
	if a.mediaMgr == nil {
		return media.NewManager("").EstimateFiles(paths, preset)
	}
	return a.mediaMgr.EstimateFiles(paths, preset)
}

// ShareFilesWithOptimization prepares selected files under the chosen opt-in preset
// (defaulting strictly to Original Quality with zero overhead) and registers them for sharing.
func (a *App) ShareFilesWithOptimization(paths []string, preset string) ([]SharedSourceView, error) {
	normPreset := media.NormalizePreset(preset)
	if normPreset == media.PresetOriginal || a.mediaMgr == nil {
		return a.AddDroppedSources(paths)
	}

	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	views := make([]SharedSourceView, 0, len(paths))
	var failures []string

	for _, p := range paths {
		res, err := a.mediaMgr.PrepareFile(ctx, p, normPreset)
		if err != nil {
			failures = append(failures, filepath.Base(p)+": "+err.Error())
			continue
		}
		displayName := res.OutputName
		if displayName == "" {
			displayName = filepath.Base(res.OutputPath)
		}
		source, addErr := a.registry.AddFileSource(res.OutputPath, displayName, "")
		if addErr != nil {
			if res.IsTempCopy {
				a.mediaMgr.RemoveTempFile(res.OutputPath)
			}
			failures = append(failures, filepath.Base(p)+": "+addErr.Error())
			continue
		}
		if res.IsTempCopy {
			a.mediaTempMu.Lock()
			a.mediaTempMap[source.ID] = res.OutputPath
			a.mediaTempMu.Unlock()
		}
		views = append(views, sharedSourceView(source))
	}

	if len(views) > 0 && a.events != nil {
		a.events.PublishPersonal("", events.TypeFilesUpdated, map[string]any{"count": len(views)})
	}
	if len(failures) > 0 {
		return views, fmt.Errorf("some files could not be prepared: %s", strings.Join(failures, "; "))
	}
	return views, nil
}

func (a *App) cleanupMediaTempForSource(sourceID string) {
	if a.mediaMgr == nil {
		return
	}
	a.mediaTempMu.Lock()
	tmpPath, ok := a.mediaTempMap[sourceID]
	if ok {
		delete(a.mediaTempMap, sourceID)
	}
	a.mediaTempMu.Unlock()
	if ok && tmpPath != "" {
		a.mediaMgr.RemoveTempFile(tmpPath)
	}
}

func (a *App) cleanupAllMediaTemp() {
	if a.mediaMgr == nil {
		return
	}
	a.mediaTempMu.Lock()
	a.mediaTempMap = make(map[string]string)
	a.mediaTempMu.Unlock()
	a.mediaMgr.Cleanup()
}
