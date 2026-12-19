// SPDX-License-Identifier: MIT
package handler

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/apimgr/vidveil/src/common/apiroute"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/paths"
)

var homepageSectionIDPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// homepageContent returns the single localized and validated model shared by HTML and API responses.
func homepageContent(r *http.Request) (apiroute.HomepageData, error) {
	locale := resolveLocale(r)
	data := apiroute.HomepageData{
		Title:         i18n.TranslateFormat(locale, "homepage.title", "project_name", paths.ProjectName),
		Description:   i18n.Translate(locale, "homepage.description"),
		LeadComponent: "Search and suggestions",
		Actions:       []apiroute.HomepageAction{},
		Stats:         []apiroute.HomepageStat{},
		Sections: []apiroute.HomepageSection{{
			ID:        "recent-searches",
			Component: "Recent searches",
		}},
	}
	return validateHomepageContent(data, locale)
}

func validateHomepageContent(data apiroute.HomepageData, locale string) (apiroute.HomepageData, error) {
	if data.LeadComponent != "" && data.LeadComponent != "Search and suggestions" {
		return apiroute.HomepageData{}, fmt.Errorf("homepage lead names an undeclared component")
	}
	if len(data.Actions) > 2 {
		return apiroute.HomepageData{}, fmt.Errorf("homepage has more than two actions")
	}
	if data.Actions == nil {
		data.Actions = []apiroute.HomepageAction{}
	}
	if data.Stats == nil {
		data.Stats = []apiroute.HomepageStat{}
	}
	if data.Sections == nil {
		data.Sections = []apiroute.HomepageSection{}
	}
	if err := validateHomepageBadge(data.Badge, locale); err != nil {
		return apiroute.HomepageData{}, err
	}
	if err := validateHomepageStats(data.Stats, locale); err != nil {
		return apiroute.HomepageData{}, err
	}
	if err := validateHomepageActions(data.Actions, locale); err != nil {
		return apiroute.HomepageData{}, err
	}
	if err := validateHomepageSections(data.Sections, locale); err != nil {
		return apiroute.HomepageData{}, err
	}
	return data, nil
}

func validateHomepageBadge(badge *apiroute.HomepageBadge, locale string) error {
	if badge == nil {
		return nil
	}
	switch badge.Status {
	case "ok", "info", "warning", "neutral":
	default:
		return fmt.Errorf("homepage badge has an invalid status")
	}
	badge.Label = i18n.Translate(locale, "homepage.badge.label")
	return nil
}

func validateHomepageStats(stats []apiroute.HomepageStat, locale string) error {
	seenStats := make(map[string]struct{}, len(stats))
	for index := range stats {
		stat := &stats[index]
		if !homepageSectionIDPattern.MatchString(stat.ID) {
			return fmt.Errorf("homepage stat %d has an invalid id", index)
		}
		if _, exists := seenStats[stat.ID]; exists {
			return fmt.Errorf("homepage stat id %q is duplicated", stat.ID)
		}
		seenStats[stat.ID] = struct{}{}
		stat.Label = i18n.Translate(locale, "homepage.stats."+stat.ID+".label")
		stat.Value = i18n.Translate(locale, "homepage.stats."+stat.ID+".value")
	}
	return nil
}

func validateHomepageActions(actions []apiroute.HomepageAction, locale string) error {
	seenActions := make(map[string]struct{}, len(actions))
	for index := range actions {
		action := &actions[index]
		if !homepageSectionIDPattern.MatchString(action.ID) {
			return fmt.Errorf("action %d has an invalid id", index)
		}
		if _, exists := seenActions[action.ID]; exists {
			return fmt.Errorf("action id %q is duplicated", action.ID)
		}
		seenActions[action.ID] = struct{}{}
		if !validHomepageURL(action.URL) {
			return fmt.Errorf("action %q has an invalid url", action.ID)
		}
		if index > 0 && action.Primary {
			return fmt.Errorf("only the first action may be primary")
		}
		action.Label = i18n.Translate(locale, "homepage.actions."+action.ID+".label")
	}
	return nil
}

func validateHomepageSections(sections []apiroute.HomepageSection, locale string) error {
	seen := make(map[string]struct{}, len(sections))
	for sectionIndex := range sections {
		section := &sections[sectionIndex]
		if !homepageSectionIDPattern.MatchString(section.ID) {
			return fmt.Errorf("section %d has an invalid id", sectionIndex)
		}
		if _, exists := seen[section.ID]; exists {
			return fmt.Errorf("section id %q is duplicated", section.ID)
		}
		seen[section.ID] = struct{}{}
		if err := validateHomepageSection(section, locale); err != nil {
			return err
		}
	}
	return nil
}

func validateHomepageSection(section *apiroute.HomepageSection, locale string) error {
	if section.Component != "" {
		if section.Component != "Recent searches" {
			return fmt.Errorf("homepage section %q names an undeclared component", section.ID)
		}
		if len(section.Items) != 0 || section.Title != "" || section.Description != "" {
			return fmt.Errorf("homepage component section %q must not contain title, description, or items", section.ID)
		}
		return nil
	}
	if section.Items == nil {
		section.Items = []apiroute.HomepageItem{}
	}
	section.Title = i18n.Translate(locale, "homepage.sections."+section.ID+".title")
	section.Description = i18n.Translate(locale, "homepage.sections."+section.ID+".description")
	return validateHomepageItems(section, locale)
}

func validateHomepageItems(section *apiroute.HomepageSection, locale string) error {
	seenItems := make(map[string]struct{}, len(section.Items))
	for itemIndex := range section.Items {
		item := &section.Items[itemIndex]
		if !homepageSectionIDPattern.MatchString(item.ID) {
			return fmt.Errorf("section %q item %d has an invalid id", section.ID, itemIndex)
		}
		if _, exists := seenItems[item.ID]; exists {
			return fmt.Errorf("section %q item id %q is duplicated", section.ID, item.ID)
		}
		seenItems[item.ID] = struct{}{}
		if item.URL != nil && !validHomepageURL(*item.URL) {
			return fmt.Errorf("section %q item %d has an invalid url", section.ID, itemIndex)
		}
		itemKey := "homepage.sections." + section.ID + ".items." + item.ID + "."
		item.Label = i18n.Translate(locale, itemKey+"label")
		item.Description = i18n.Translate(locale, itemKey+"description")
	}
	return nil
}

func validHomepageURL(raw string) bool {
	if raw == "" || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\\\r\n\t") {
		return false
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if strings.HasPrefix(raw, "/") {
		return !strings.HasPrefix(raw, "//") && !parsed.IsAbs() && parsed.Host == ""
	}
	return parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil
}

// APIHomepage returns the homepage content using the canonical API envelope.
func (h *SearchHandler) APIHomepage(w http.ResponseWriter, r *http.Request) {
	data, err := homepageContent(r)
	if err != nil {
		WriteJSON(w, http.StatusInternalServerError, APIResponse{OK: false, Error: CodeServerError, Message: "Homepage content is invalid"})
		return
	}
	WriteJSON(w, http.StatusOK, APIResponse{OK: true, Data: data})
}
