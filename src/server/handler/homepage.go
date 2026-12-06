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
	if data.Badge != nil {
		switch data.Badge.Status {
		case "ok", "info", "warning", "neutral":
		default:
			return apiroute.HomepageData{}, fmt.Errorf("homepage badge has an invalid status")
		}
		data.Badge.Label = i18n.Translate(locale, "homepage.badge.label")
	}
	seenStats := make(map[string]struct{}, len(data.Stats))
	for index := range data.Stats {
		stat := &data.Stats[index]
		if !homepageSectionIDPattern.MatchString(stat.ID) {
			return apiroute.HomepageData{}, fmt.Errorf("homepage stat %d has an invalid id", index)
		}
		if _, exists := seenStats[stat.ID]; exists {
			return apiroute.HomepageData{}, fmt.Errorf("homepage stat id %q is duplicated", stat.ID)
		}
		seenStats[stat.ID] = struct{}{}
		stat.Label = i18n.Translate(locale, "homepage.stats."+stat.ID+".label")
		stat.Value = i18n.Translate(locale, "homepage.stats."+stat.ID+".value")
	}
	seenActions := make(map[string]struct{}, len(data.Actions))
	for index := range data.Actions {
		action := &data.Actions[index]
		if !homepageSectionIDPattern.MatchString(action.ID) {
			return apiroute.HomepageData{}, fmt.Errorf("action %d has an invalid id", index)
		}
		if _, exists := seenActions[action.ID]; exists {
			return apiroute.HomepageData{}, fmt.Errorf("action id %q is duplicated", action.ID)
		}
		seenActions[action.ID] = struct{}{}
		if !validHomepageURL(action.URL) {
			return apiroute.HomepageData{}, fmt.Errorf("action %q has an invalid url", action.ID)
		}
		if index > 0 && action.Primary {
			return apiroute.HomepageData{}, fmt.Errorf("only the first action may be primary")
		}
		action.Label = i18n.Translate(locale, "homepage.actions."+action.ID+".label")
	}
	if data.Sections == nil {
		data.Sections = []apiroute.HomepageSection{}
	}
	seen := make(map[string]struct{}, len(data.Sections))
	for sectionIndex := range data.Sections {
		section := &data.Sections[sectionIndex]
		if !homepageSectionIDPattern.MatchString(section.ID) {
			return apiroute.HomepageData{}, fmt.Errorf("section %d has an invalid id", sectionIndex)
		}
		if _, exists := seen[section.ID]; exists {
			return apiroute.HomepageData{}, fmt.Errorf("section id %q is duplicated", section.ID)
		}
		seen[section.ID] = struct{}{}
		if section.Component != "" {
			if section.Component != "Recent searches" {
				return apiroute.HomepageData{}, fmt.Errorf("homepage section %q names an undeclared component", section.ID)
			}
			if len(section.Items) != 0 || section.Title != "" || section.Description != "" {
				return apiroute.HomepageData{}, fmt.Errorf("homepage component section %q must not contain title, description, or items", section.ID)
			}
			continue
		}
		if section.Items == nil {
			section.Items = []apiroute.HomepageItem{}
		}
		section.Title = i18n.Translate(locale, "homepage.sections."+section.ID+".title")
		section.Description = i18n.Translate(locale, "homepage.sections."+section.ID+".description")
		seenItems := make(map[string]struct{}, len(section.Items))
		for itemIndex, item := range section.Items {
			if !homepageSectionIDPattern.MatchString(item.ID) {
				return apiroute.HomepageData{}, fmt.Errorf("section %q item %d has an invalid id", section.ID, itemIndex)
			}
			if _, exists := seenItems[item.ID]; exists {
				return apiroute.HomepageData{}, fmt.Errorf("section %q item id %q is duplicated", section.ID, item.ID)
			}
			seenItems[item.ID] = struct{}{}
			if item.URL != nil && !validHomepageURL(*item.URL) {
				return apiroute.HomepageData{}, fmt.Errorf("section %q item %d has an invalid url", section.ID, itemIndex)
			}
			itemKey := "homepage.sections." + section.ID + ".items." + item.ID + "."
			section.Items[itemIndex].Label = i18n.Translate(locale, itemKey+"label")
			section.Items[itemIndex].Description = i18n.Translate(locale, itemKey+"description")
		}
	}
	return data, nil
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
