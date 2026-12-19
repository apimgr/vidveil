// SPDX-License-Identifier: MIT
package handler

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/common/i18n"
)

func TestContactPageChooserHasNoFormControls(t *testing.T) {
	setRealTemplatesFS(t)
	h := newServerHandler(t)
	request := httptest.NewRequest(http.MethodGet, "/server/contact", nil)
	request.Header.Set("User-Agent", "Mozilla/5.0")
	response := httptest.NewRecorder()
	h.ContactPage(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("chooser status = %d, want %d", response.Code, http.StatusOK)
	}
	content := contactProse(response.Body.String())
	if regexp.MustCompile(`(?i)<(?:input|textarea|select)\b`).MatchString(content) {
		t.Fatalf("contact chooser must not render form controls inside its content: %s", content)
	}
}

func TestSecurityContactLengthUsesTrimmedUnicodeCharacters(t *testing.T) {
	for _, field := range []string{"name", "credit_handle"} {
		for _, test := range []struct {
			count int
			want  string
		}{{100, ""}, {101, field}} {
			form := url.Values{field: {strings.Repeat("🛡", test.count)}}
			request := httptest.NewRequest(http.MethodPost, "/server/contact", strings.NewReader(form.Encode()))
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if got := securityContactLengthError(request); got != test.want {
				t.Errorf("securityContactLengthError(%s, %d Unicode characters) = %q, want %q", field, test.count, got, test.want)
			}
		}
	}
}

func TestReportContactLengthUsesTrimmedUnicodeCharacters(t *testing.T) {
	for _, test := range []struct {
		field string
		limit int
	}{{"name", 100}, {"email", 254}, {"subject", 200}, {"message", 5000}} {
		requestFor := func(value string) *http.Request {
			form := url.Values{
				"type":    {"privacy"},
				"name":    {"Researcher"},
				"email":   {"researcher@example.com"},
				"subject": {"Privacy request"},
				"message": {"Please help."},
			}
			form.Set(test.field, value)
			request := httptest.NewRequest(http.MethodPost, "/server/contact", strings.NewReader(form.Encode()))
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			return request
		}
		if got := reportContactFieldError(requestFor(strings.Repeat("🛡", test.limit))); got != "" {
			t.Errorf("reportContactFieldError(%s, %d Unicode characters) = %q, want empty", test.field, test.limit, got)
		}
		if got := reportContactFieldError(requestFor(strings.Repeat("🛡", test.limit+1))); got != test.field {
			t.Errorf("reportContactFieldError(%s, %d Unicode characters) = %q, want %q", test.field, test.limit+1, got, test.field)
		}
	}
}

func TestContactAPIFieldDescriptorsMatchConditionalContract(t *testing.T) {
	for _, fields := range [][]map[string]interface{}{reportContactFields(), securityContactAPIFields()} {
		for _, field := range fields {
			for _, key := range []string{"max_length", "required_when", "max_length_when"} {
				if _, exists := field[key]; !exists {
					t.Errorf("field %q omits descriptor key %q", field["name"], key)
				}
			}
		}
	}
	var reportedURL, researcherGPG, creditHandle map[string]interface{}
	for _, field := range reportContactFields() {
		if field["name"] == "reported_url" {
			reportedURL = field
		}
	}
	for _, field := range securityContactAPIFields() {
		if field["name"] == "type" || field["name"] == "subject" || field["name"] == "message" {
			t.Errorf("security API fields must replace generic type/subject/message fields: %#v", field)
		}
		switch field["name"] {
		case "researcher_gpg":
			researcherGPG = field
		case "credit_handle":
			creditHandle = field
		}
	}
	requiredWhen, ok := reportedURL["required_when"].(map[string]interface{})
	if !ok || requiredWhen["field"] != "type" {
		t.Fatalf("reported_url required_when = %#v", reportedURL["required_when"])
	}
	for _, fields := range [][]map[string]interface{}{reportContactFields(), securityContactAPIFields()} {
		for _, field := range fields {
			switch field["name"] {
			case "form_token":
				if field["max_length"] != 128 {
					t.Errorf("form_token max_length = %#v, want 128", field["max_length"])
				}
			case "step":
				if field["max_length"] != 10 {
					t.Errorf("step max_length = %#v, want 10", field["max_length"])
				}
			}
		}
	}
	values, ok := requiredWhen["in"].([]string)
	if !ok || strings.Join(values, ",") != "abuse,dmca" {
		t.Errorf("reported_url required_when values = %#v, want in [abuse, dmca]", requiredWhen)
	}
	if got := researcherGPG["max_length_when"]; got == nil {
		t.Error("researcher_gpg must publish its URL-specific max_length_when rule")
	}
	creditRule, ok := creditHandle["required_when"].(map[string]string)
	if !ok || creditRule["field"] != "credit_preference" || creditRule["equals"] != "handle" {
		t.Errorf("credit_handle required_when = %#v", creditHandle["required_when"])
	}
}

func TestSecurityContactReviewUsesSummaryAsSubject(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/contact?security_id=valid", nil)
	request.Form = map[string][]string{"email": {"researcher@example.test"}, "summary": {"Vulnerability summary"}}
	got := contactReviewSummary(request, true)
	if got["type"] != "security" || got["email"] != "researcher@example.test" || got["subject"] != "Vulnerability summary" {
		t.Fatalf("security review summary = %#v", got)
	}
}

func TestContactPageTypeFormsMatchFieldContracts(t *testing.T) {
	t.Setenv("DOMAIN", "vidveil.example.com")
	setRealTemplatesFS(t)
	h := newServerHandler(t)
	namePattern := regexp.MustCompile(`(?i)<(?:input|textarea|select)\b([^>]*)\bname="([^"]+)"([^>]*)>`)
	requiredPattern := regexp.MustCompile(`(?i)(?:^|\s)required(?:\s|=|$)`)
	tests := []struct {
		typeName string
		all      []string
		required []string
	}{
		{"abuse", []string{"captcha_answer", "captcha_id", "email", "form_token", "message", "name", "reason", "reported_url", "step", "subject", "type", "website"}, []string{"captcha_answer", "email", "message", "name", "reason", "reported_url", "subject"}},
		{"dmca", []string{"accuracy", "captcha_answer", "captcha_id", "copyrighted_work", "email", "form_token", "good_faith", "message", "name", "reported_url", "signature", "step", "subject", "type", "website"}, []string{"accuracy", "captcha_answer", "copyrighted_work", "email", "good_faith", "message", "name", "reported_url", "signature", "subject"}},
		{"privacy", []string{"captcha_answer", "captcha_id", "email", "form_token", "message", "name", "request_kind", "step", "subject", "type", "website"}, []string{"captcha_answer", "email", "message", "name", "request_kind", "subject"}},
	}
	for _, test := range tests {
		t.Run(test.typeName, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "https://vidveil.example.com/server/contact?type="+test.typeName, nil)
			request.Host = "vidveil.example.com"
			request.Header.Set("User-Agent", "Mozilla/5.0")
			response := httptest.NewRecorder()
			h.ContactPage(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
			}
			content := contactProse(response.Body.String())
			gotNames := make([]string, 0)
			gotRequired := make(map[string]bool)
			hiddenRequired := make(map[string]bool)
			for _, match := range namePattern.FindAllStringSubmatch(content, -1) {
				gotNames = append(gotNames, match[2])
				gotRequired[match[2]] = requiredPattern.MatchString(match[1] + " " + match[3])
				if strings.Contains(strings.ToLower(match[1]+" "+match[3]), `type="hidden"`) {
					hiddenRequired[match[2]] = gotRequired[match[2]]
				}
			}
			sort.Strings(gotNames)
			if strings.Join(gotNames, ",") != strings.Join(test.all, ",") {
				t.Errorf("form names = %v, want exactly %v", gotNames, test.all)
			}
			for _, name := range test.required {
				if !gotRequired[name] {
					t.Errorf("required field %q lacks required attribute", name)
				}
			}
			for _, name := range []string{"captcha_id", "form_token", "type"} {
				if hiddenRequired[name] {
					t.Errorf("hidden field %q must be validated server-side without the unsupported required attribute", name)
				}
			}
			requiredCue := i18n.Translate("en", "contact.required")
			if !strings.Contains(content, requiredCue) {
				t.Error("form is missing its translated visible required cue")
			}
			if test.typeName != "privacy" {
				wantHelp := i18n.TranslateFormat("en", "contact.reported_url_help", "fqdn", request.Host)
				if !strings.Contains(content, wantHelp) {
					t.Errorf("reported URL help = %q, want translated help with request FQDN %q", content, request.Host)
				}
			}
		})
	}
}

func TestContactPageSecurityFormUsesTranslatedRequiredAndOptionalCues(t *testing.T) {
	setRealTemplatesFS(t)
	h, securityID := newSecurityTestHandler(t)
	request := httptest.NewRequest(http.MethodGet, "/server/contact?security_id="+securityID, nil)
	request.Header.Set("User-Agent", "Mozilla/5.0")
	response := httptest.NewRecorder()
	h.ContactPage(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("security form status = %d, want %d", response.Code, http.StatusOK)
	}
	content := contactProse(response.Body.String())
	namePattern := regexp.MustCompile(`(?i)<(?:input|textarea|select)\b([^>]*)\bname="([^"]+)"([^>]*)>`)
	requiredPattern := regexp.MustCompile(`(?i)(?:^|\s)required(?:\s|=|$)`)
	gotNames := make([]string, 0)
	gotRequired := make(map[string]bool)
	hiddenRequired := make(map[string]bool)
	for _, match := range namePattern.FindAllStringSubmatch(content, -1) {
		gotNames = append(gotNames, match[2])
		gotRequired[match[2]] = requiredPattern.MatchString(match[1] + " " + match[3])
		if strings.Contains(strings.ToLower(match[1]+" "+match[3]), `type="hidden"`) {
			hiddenRequired[match[2]] = gotRequired[match[2]]
		}
	}
	sort.Strings(gotNames)
	wantNames := []string{"captcha_answer", "captcha_id", "component", "component_other", "credit_handle", "credit_preference", "cve_requested", "disclosure_agreement", "disclosure_days", "email", "endpoint", "form_token", "impact", "name", "researcher_gpg", "security_id", "severity", "step", "steps", "suggested_fix", "summary", "website"}
	if strings.Join(gotNames, ",") != strings.Join(wantNames, ",") {
		t.Errorf("security form names = %v, want exactly %v", gotNames, wantNames)
	}
	for _, name := range []string{"captcha_answer", "component", "credit_preference", "disclosure_agreement", "email", "impact", "name", "severity", "steps", "summary"} {
		if !gotRequired[name] {
			t.Errorf("required security field %q lacks required attribute", name)
		}
	}
	for name, required := range hiddenRequired {
		if required {
			t.Errorf("hidden field %q must be validated server-side without the unsupported required attribute", name)
		}
	}
	for _, key := range []string{"contact.required", "contact.optional"} {
		cue := i18n.Translate("en", key)
		if !strings.Contains(content, cue) {
			t.Errorf("security form is missing translated cue %q", key)
		}
	}
	if strings.Contains(content, "((required))") || strings.Contains(content, "((optional))") {
		t.Error("security form duplicated the translated required/optional cues")
	}
}

func TestContactPageHoneypotMatchesAntispamContract(t *testing.T) {
	setRealTemplatesFS(t)
	h := newServerHandler(t)
	request := httptest.NewRequest(http.MethodGet, "/server/contact?type=abuse", nil)
	request.Header.Set("User-Agent", "Mozilla/5.0")
	response := httptest.NewRecorder()
	h.ContactPage(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}
	content := contactProse(response.Body.String())
	pattern := regexp.MustCompile(`(?is)<div class="contact-honeypot" aria-hidden="true">\s*<label for="website">([^<]+)</label>\s*<input\b([^>]*)>\s*</div>`)
	matches := pattern.FindAllStringSubmatch(content, -1)
	if len(matches) != 1 || strings.TrimSpace(matches[0][1]) != i18n.Translate("en", "contact.label_honeypot") {
		t.Fatalf("expected one labelled aria-hidden honeypot wrapper: %s", content)
	}
	attrs := matches[0][2]
	for _, want := range []string{`type="text"`, `id="website"`, `name="website"`, `tabindex="-1"`, `autocomplete="off"`} {
		if !strings.Contains(attrs, want) {
			t.Errorf("honeypot is missing %s", want)
		}
	}
	if regexp.MustCompile(`(?i)(?:^|\s)disabled(?:\s|=|$)`).MatchString(attrs) {
		t.Error("honeypot must not be disabled")
	}
	if strings.Contains(matches[0][0], "style=") || strings.Contains(matches[0][0], "display:none") {
		t.Error("honeypot must use the shared offscreen class, not inline hiding")
	}
}
