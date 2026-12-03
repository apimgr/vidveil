// SPDX-License-Identifier: MIT
// Package service exposes Vidveil's project-specific search service contract.
package service

import "github.com/apimgr/vidveil/src/server/service/engine"

const (
	FeaturePagination       = engine.FeaturePagination
	FeatureSorting          = engine.FeatureSorting
	FeatureFiltering        = engine.FeatureFiltering
	FeatureThumbnailPreview = engine.FeatureThumbnailPreview
)

type (
	Capabilities             = engine.Capabilities
	CircuitResetter          = engine.CircuitResetter
	ConfigurableSearchEngine = engine.ConfigurableSearchEngine
	Feature                  = engine.Feature
	HealthTracker            = engine.HealthTracker
	SearchEngine             = engine.SearchEngine
	TorClientProvider        = engine.TorClientProvider
	TorConfigurableEngine    = engine.TorConfigurableEngine
)

var NewBaseEngine = engine.NewBaseEngine
