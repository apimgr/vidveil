// SPDX-License-Identifier: MIT
// AI.md PART 22: deterministic coverage for cumulative update-channel matching.
package maintenance

import (
	"testing"
	"time"
)

func TestMatchesBranch(t *testing.T) {
	cases := []struct {
		name   string
		tag    string
		prerel bool
		branch string
		want   bool
	}{
		{"stable release matches stable branch", "v1.2.3", false, "stable", true},
		{"uppercase V stable release matches stable branch", "V1.2.3", false, "stable", true},
		{"unprefixed stable release matches stable branch", "1.2.3", false, "stable", true},
		{"stable release matches beta branch", "v1.2.3", false, "beta", true},
		{"stable release matches devel branch", "v1.2.3", false, "devel", true},
		{"beta prerelease matches beta branch", "20261130123000-beta", true, "beta", true},
		{"uppercase V semver beta matches beta branch", "V1.2.3-beta", true, "beta", true},
		{"beta build metadata is rejected", "1.2.3-beta+build.1", true, "beta", false},
		{"stable build metadata is rejected", "1.2.3+build.1", false, "stable", false},
		{"beta prerelease matches devel branch", "20261130123000-beta", true, "devel", true},
		{"beta prerelease excluded from stable branch", "20261130123000-beta", true, "stable", false},
		{"malformed beta timestamp excluded", "202611301230-beta", true, "beta", false},
		{"invalid beta calendar date excluded", "20260230000000-beta", true, "devel", false},
		{"non-semver stable tag excluded", "latest", false, "beta", false},
		{"devel release matches devel branch", "devel", true, "devel", true},
		{"devel release excluded from beta branch", "devel", true, "beta", false},
		{"devel release excluded from stable branch", "devel", true, "stable", false},
		{"timestamp prerelease excluded from devel", "20260725123045", true, "devel", false},
		{"dotted timestamp prerelease excluded from devel", "2026.07.251230", true, "devel", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := GitHubRelease{TagName: tc.tag, Prerelease: tc.prerel}
			if got := matchesBranch(r, tc.branch); got != tc.want {
				t.Errorf("matchesBranch(tag=%q prerelease=%v, %q) = %v, want %v",
					tc.tag, tc.prerel, tc.branch, got, tc.want)
			}
		})
	}
}

func TestSelectLatestStableReleaseNormalizesUppercaseV(t *testing.T) {
	releases := []GitHubRelease{
		{TagName: "v1.2.4"},
		{TagName: "V1.2.5"},
	}
	got := selectLatestStableRelease(releases)
	if got == nil || got.TagName != "V1.2.5" {
		t.Fatalf("selectLatestStableRelease() = %#v, want V1.2.5", got)
	}
}

func TestCompareVersions(t *testing.T) {
	tests := []struct {
		name string
		a    string
		b    string
		want int
	}{
		{name: "stable semver", a: "1.10.0", b: "1.9.9", want: 1},
		{name: "semver beta", a: "1.0.1-beta", b: "1.0.0-beta", want: 1},
		{name: "semver build metadata is invalid", a: "1.0.1+build.1", b: "1.0.0", want: 0},
		{name: "mixed beta formats are incomparable", a: "20261130123000-beta", b: "1.2.3-beta", want: 0},
		{name: "beta timestamp", a: "20261130123000-beta", b: "20261130122959-beta", want: 1},
		{name: "cross format incomparable", a: "20261130123000-beta", b: "1.2.3", want: 0},
		{name: "malformed beta incomparable", a: "202611301230-beta", b: "20261130122959-beta", want: 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := compareVersions(test.a, test.b); got != test.want {
				t.Fatalf("compareVersions(%q, %q) = %d, want %d", test.a, test.b, got, test.want)
			}
		})
	}
}

func TestIsNewerRelease(t *testing.T) {
	published := time.Date(2026, time.November, 30, 12, 30, 0, 0, time.UTC)
	currentPublished := published.Add(-time.Hour)
	tests := []struct {
		name       string
		latest     string
		current    string
		currentAt  time.Time
		hasCurrent bool
		buildEpoch int64
		want       bool
	}{
		{name: "newer beta timestamp", latest: "20261130123000-beta", current: "20261130122959-beta", want: true},
		{name: "newer semver beta", latest: "1.2.4-beta", current: "1.2.3-beta", want: true},
		{name: "mixed beta formats use publication time", latest: "1.2.4-beta", current: "20261130122959-beta", currentAt: currentPublished, hasCurrent: true, want: true},
		{name: "cross format compares exact current release publication", latest: "20261130123000-beta", current: "1.2.3", currentAt: currentPublished, hasCurrent: true, buildEpoch: published.Unix() + 1, want: true},
		{name: "cross format rejects candidate older than current publication", latest: "20261130123000-beta", current: "1.2.3", currentAt: published, hasCurrent: true, buildEpoch: published.Unix() - 1, want: false},
		{name: "cross format falls back to build epoch when current release is missing", latest: "20261130123000-beta", current: "1.2.3", buildEpoch: published.Unix() - 1, want: true},
		{name: "cross format without baseline is not newer", latest: "20261130123000-beta", current: "1.2.3", want: false},
		{name: "newer stable semver", latest: "1.2.4", current: "1.2.3", want: true},
		{name: "older stable version", latest: "1.2.3", current: "1.2.4", want: false},
		{name: "same version is current", latest: "1.2.3", current: "1.2.3", want: false},
		{name: "devel exact one hour after current publication is not newer", latest: "devel", current: "1.2.3", currentAt: currentPublished, hasCurrent: true, buildEpoch: published.Unix() + 1, want: false},
		{name: "devel more than one hour after current publication is newer", latest: "devel", current: "1.2.3", currentAt: currentPublished.Add(-time.Second), hasCurrent: true, buildEpoch: published.Unix() + 1, want: true},
		{name: "devel exact one hour after build epoch is not newer", latest: "devel", current: "1.2.3", buildEpoch: currentPublished.Unix(), want: false},
		{name: "devel more than one hour after build epoch is newer", latest: "devel", current: "1.2.3", buildEpoch: currentPublished.Add(-time.Second).Unix(), want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := isNewerRelease(test.latest, test.current, published, test.currentAt, test.hasCurrent, test.buildEpoch); got != test.want {
				t.Fatalf("isNewerRelease() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestSelectLatestReleaseUsesSpecificationOrdering(t *testing.T) {
	stableOld := GitHubRelease{TagName: "v1.9.0", PublishedAt: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
	stableLatest := GitHubRelease{TagName: "v1.10.0", PublishedAt: time.Date(2026, 11, 30, 12, 10, 0, 0, time.UTC)}
	betaOld := GitHubRelease{TagName: "20261130120000-beta", Prerelease: true, PublishedAt: time.Date(2026, 11, 30, 12, 20, 0, 0, time.UTC)}
	betaLatest := GitHubRelease{TagName: "20261130130000-beta", Prerelease: true, PublishedAt: time.Date(2026, 11, 30, 12, 30, 0, 0, time.UTC)}
	devel := GitHubRelease{TagName: "devel", Prerelease: true, PublishedAt: time.Date(2026, 11, 30, 12, 40, 0, 0, time.UTC)}
	releases := []GitHubRelease{devel, stableOld, betaOld, stableLatest, betaLatest}

	if got := selectLatestRelease("stable", releases); got == nil || got.TagName != stableLatest.TagName {
		t.Errorf("stable candidate = %+v, want %s by SemVer", got, stableLatest.TagName)
	}
	if got := selectLatestRelease("beta", releases); got == nil || got.TagName != betaLatest.TagName {
		t.Errorf("beta candidate = %+v, want %s by beta timestamp then publication time", got, betaLatest.TagName)
	}
	if got := selectLatestRelease("devel", releases); got == nil || got.TagName != devel.TagName {
		t.Errorf("devel candidate = %+v, want newest published release %s", got, devel.TagName)
	}

	stableTie := stableLatest
	stableTie.PublishedAt = betaLatest.PublishedAt
	if got := selectLatestRelease("beta", []GitHubRelease{betaLatest, stableTie}); got == nil || got.TagName != stableTie.TagName {
		t.Errorf("beta publication-time tie = %+v, want stable release %s", got, stableTie.TagName)
	}

	semverBeta := GitHubRelease{TagName: "v1.2.3-beta", Prerelease: true, PublishedAt: betaOld.PublishedAt}
	newerTimestamp := GitHubRelease{TagName: "20261130123000-beta", Prerelease: true, PublishedAt: betaLatest.PublishedAt}
	if got := selectLatestRelease("beta", []GitHubRelease{semverBeta, newerTimestamp}); got == nil || got.TagName != newerTimestamp.TagName {
		t.Errorf("mixed beta formats = %+v, want newest publication %s", got, newerTimestamp.TagName)
	}
}
