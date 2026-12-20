// SPDX-License-Identifier: MIT
package handler

import (
	"fmt"
	"net/http"
	"net/mail"
	"net/url"
	"strings"

	"github.com/apimgr/vidveil/src/common/httputil"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/notify"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
)

func contactBoolValue(value string) bool {
	parsed, err := config.ParseBool(value, false)
	return err == nil && parsed
}

func (h *ServerHandler) contactPageWorkflow(w http.ResponseWriter, r *http.Request) {
	securityID := h.securityIDFromRequest(r)
	securityMode := securityID != "" && h.validSecurityID(r, securityID)
	if securityID != "" && !securityMode && !httputil.IsHeadRequest(r) {
		h.logSecurityEvent("security.security_id_invalid", r, invalidSecurityIDLogDetails(securityID, r.UserAgent()))
		securityID = ""
	}
	if !h.appConfig.Server.Pages.Contact.Enabled {
		http.NotFound(w, r)
		return
	}
	if securityMode && r.Method == http.MethodPost {
		h.handleSecurityReportSubmit(w, r, securityID)
		return
	}
	if r.Method == http.MethodPost {
		h.handleContactReportSubmit(w, r)
		return
	}
	data := map[string]interface{}{
		"ContactEnabled": true,
		"AbuseEmail":     h.publicAbuseEmail(),
		"Robots":         "noindex,nofollow",
		"ContactTypes":   h.contactTypes(securityMode),
	}
	_, fqdn, _ := urlvar.GetURLVars(r)
	data["FQDN"] = fqdn
	contactType := strings.TrimSpace(httputil.QueryTextValue(r, "type"))
	if containsString(h.contactTypes(securityMode), contactType) {
		data["ContactType"] = contactType
	}
	if securityMode {
		data["SecurityMode"] = true
		data["SecurityID"] = securityID
		data["DefaultDisclosureDays"] = h.defaultDisclosureDays()
		data["Components"] = h.securityComponentOptions()
	}
	h.renderServerTemplate(w, r, "server-contact", data)
}

func (h *ServerHandler) contactTypes(securityMode bool) []string {
	types := []string{"abuse", "dmca", "privacy"}
	if securityMode {
		types = append(types, "security")
	}
	return types
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func contactSecurityIDHash(id string) string { return shortContactDigest(id) }

func invalidSecurityIDLogDetails(id, userAgent string) map[string]interface{} {
	if id != "" {
		userAgent = strings.ReplaceAll(userAgent, id, "[REDACTED]")
	}
	return map[string]interface{}{
		"user_agent":       userAgent,
		"supplied_id_hash": contactSecurityIDHash(id),
	}
}

func (h *ServerHandler) handleContactReportSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, contactBodyLimit)
	if err := r.ParseForm(); err != nil {
		status := http.StatusBadRequest
		if IsRequestBodyTooLarge(err) {
			status = http.StatusRequestEntityTooLarge
		}
		h.renderContactFailure(withResponseStatus(w, status), r, "Invalid form submission.")
		return
	}
	if h.contactOriginError(r) {
		h.contactBlock(r, "origin")
		h.renderContactFailure(w, r, "Please submit the form from this site.")
		return
	}
	step := strings.TrimSpace(httputil.FormTextValue(r, "step"))
	if step == "" {
		step = "submit"
	}
	if step == "edit" {
		h.renderContactFormValues(w, r, "", "")
		return
	}
	if h.contactIsBanned(r) {
		h.contactBlock(r, "banned")
		writeContactBanned(w, r, false)
		return
	}
	if !h.validateContactReportShape(w, r) {
		return
	}
	if step == "submit" {
		h.reviewContactReportSubmission(w, r)
		return
	}
	if step != "confirm" {
		h.contactBlock(r, "shape")
		h.renderContactFailure(w, r, "Invalid form submission.")
		return
	}
	h.confirmContactReportSubmission(w, r)
}

func (h *ServerHandler) validateContactReportShape(w http.ResponseWriter, r *http.Request) bool {
	if reason := h.contactShapeError(r, false); reason != "" {
		h.contactBlock(r, reason)
		h.renderContactFailure(withResponseStatus(w, http.StatusBadRequest), r, "Invalid form submission.")
		return false
	}
	if reportContactFieldError(r) != "" {
		h.contactBlock(r, "shape")
		h.renderContactFailure(withResponseStatus(w, http.StatusBadRequest), r, "Invalid form submission.")
		return false
	}
	return true
}

func (h *ServerHandler) reviewContactReportSubmission(w http.ResponseWriter, r *http.Request) {
	flags := ""
	if h.contactHoneypotFilled(r) {
		flags = "d"
		if h.contactBlock(r, "honeypot") {
			writeContactBanned(w, r, false)
			return
		}
	} else if !h.validateContactReportContent(w, r) {
		return
	}
	if reason := h.checkContactRate(r, false); reason != "" {
		h.contactFormFailure(w, r, reason, false)
		return
	}
	token := h.issueContactReviewToken(r, flags)
	if token == "" {
		h.renderContactFailure(w, r, "We could not process your message. Please try again later.")
		return
	}
	h.renderContactFormValues(w, r, token, "")
}

func (h *ServerHandler) validateContactReportContent(w http.ResponseWriter, r *http.Request) bool {
	if reason := h.contactFormTokenFailure(r); reason != "" {
		h.contactFormFailure(w, r, reason, false)
		return false
	}
	if !h.verifyCaptcha(r) {
		h.contactFormFailure(w, r, "captcha", false)
		return false
	}
	if reason := h.contactContentError(r); reason != "" {
		h.contactFormFailure(w, r, reason, false)
		return false
	}
	typeName := httputil.FormTextValue(r, "type")
	if (typeName == "abuse" || typeName == "dmca") && !h.validReportedContactURL(r, httputil.FormTextValue(r, "reported_url")) {
		h.contactFormFailure(w, r, "content", false)
		return false
	}
	return true
}

func (h *ServerHandler) confirmContactReportSubmission(w http.ResponseWriter, r *http.Request) {
	flags, valid := h.validContactReviewToken(r)
	if !valid || !contactBoolValue(httputil.FormTextValue(r, "confirmed")) {
		h.contactBlock(r, "review")
		h.renderContactFormValues(w, r, h.issueContactReviewToken(r, ""), "Please read the details and confirm.")
		return
	}
	if reason := h.contactRateError(r); reason != "" {
		h.contactFormFailure(w, r, reason, false)
		return
	}
	if flags == "d" {
		h.renderContactSuccess(w, r)
		return
	}
	if h.duplicateContact(r) {
		if h.contactBlock(r, "duplicate") {
			writeContactBanned(w, r, false)
			return
		}
		h.renderContactSuccess(w, r)
		return
	}
	if !h.validateContactReportDelivery(w, r) {
		return
	}
	if err := h.sendReportEmail(r); err != nil {
		h.releaseContactRate(r)
		h.forgetContactDuplicate(r)
		h.renderContactFailure(w, r, "We could not send your report. Please try again later.")
		return
	}
	h.dispatchContactNotification(r)
	h.renderContactSuccess(w, r)
}

func (h *ServerHandler) validateContactReportDelivery(w http.ResponseWriter, r *http.Request) bool {
	name := strings.TrimSpace(httputil.FormTextValue(r, "name"))
	address := strings.TrimSpace(httputil.FormTextValue(r, "email"))
	subject := strings.TrimSpace(httputil.FormTextValue(r, "subject"))
	message := strings.TrimSpace(httputil.FormTextValue(r, "message"))
	if _, err := mail.ParseAddress(address); err != nil {
		h.renderContactFailure(w, r, "Please provide a valid email address.")
		return false
	}
	if field := contactFieldLengthError(name, address, subject, message); field != "" {
		h.renderContactFailure(w, r, "The "+field+" field is too long. Please shorten it and try again.")
		return false
	}
	return true
}

func (h *ServerHandler) dispatchContactNotification(r *http.Request) {
	if h.notifyDispatcher != nil {
		role := notify.RoleGeneral
		if httputil.FormTextValue(r, "type") == "abuse" || httputil.FormTextValue(r, "type") == "dmca" {
			role = notify.RoleAbuse
		}
		body := fmt.Sprintf("Type: %s\nName: %s\nEmail: %s\n\n%s", httputil.FormTextValue(r, "type"), httputil.FormTextValue(r, "name"), httputil.FormTextValue(r, "email"), httputil.FormTextValue(r, "message"))
		h.notifyDispatcher.Send(r.Context(), role, notify.Payload{Event: "contact." + httputil.FormTextValue(r, "type"), Subject: httputil.FormTextValue(r, "subject"), Body: body, Severity: notify.SeverityInfo})
	}
}

func (h *ServerHandler) apiContactWorkflow(w http.ResponseWriter, r *http.Request) {
	if !h.appConfig.Server.Pages.Contact.Enabled {
		SendLocalizedError(w, r, CodeNotFound, "error.not_found")
		return
	}
	if r.Method == http.MethodGet || httputil.IsHeadRequest(r) {
		h.apiContactFormDescriptor(w, r)
		return
	}
	if r.Method != http.MethodPost {
		SendLocalizedError(w, r, CodeMethodNotAllowed, "error.method_not_allowed")
		return
	}
	h.apiContactSubmit(w, r)
}

func (h *ServerHandler) apiContactFormDescriptor(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	securityMode := h.apiContactSecurityMode(r)
	types := []string{"abuse", "dmca", "privacy"}
	fields := reportContactFields()
	if securityMode {
		types = append(types, "security")
		fields = securityContactAPIFields()
	}
	formToken := h.issueContactFormToken(r)
	if httputil.IsHeadRequest(r) {
		formToken = contactFormTokenPlaceholder()
	}
	WriteJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "data": map[string]interface{}{
		"fields": fields, "types": types, "captcha": h.apiCaptchaDescriptor(r),
		"form_token":   formToken,
		"security_url": urlvar.BuildURL(r, "/server/security"),
		"abuse_email":  h.publicAbuseEmail(),
	}})
}

func (h *ServerHandler) apiContactSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, contactBodyLimit)
	if err := r.ParseForm(); err != nil {
		if IsRequestBodyTooLarge(err) {
			SendRequestBodyTooLarge(w, r)
		} else {
			SendLocalizedError(w, r, CodeBadRequest, "error.invalid_input")
		}
		return
	}
	securityID := h.securityIDFromRequest(r)
	securityMode := h.apiContactSecurityModeForID(r, securityID)
	if !h.validateAPIContactShape(w, r, securityMode) {
		return
	}
	step := strings.TrimSpace(httputil.FormTextValue(r, "step"))
	if step == "" {
		step = "submit"
	}
	switch step {
	case "submit":
		h.reviewAPIContactSubmission(w, r, securityMode)
	case "confirm":
		h.confirmAPIContactSubmission(w, r, securityID, securityMode)
	default:
		SendLocalizedError(w, r, CodeValidation, "error.invalid_input")
	}
}

func (h *ServerHandler) apiContactSecurityMode(r *http.Request) bool {
	id := httputil.QueryTextValue(r, "security_id")
	return h.apiContactSecurityModeForID(r, id)
}

func (h *ServerHandler) apiContactSecurityModeForID(r *http.Request, id string) bool {
	if id == "" {
		return false
	}
	if h.validSecurityID(r, id) {
		return true
	}
	h.logSecurityEvent("security.security_id_invalid", r, invalidSecurityIDLogDetails(id, r.UserAgent()))
	return false
}

func (h *ServerHandler) validateAPIContactShape(w http.ResponseWriter, r *http.Request, securityMode bool) bool {
	if h.contactIsBanned(r) {
		h.contactBlock(r, "banned")
		writeContactBanned(w, r, true)
		return false
	}
	if reason := h.contactShapeError(r, securityMode); reason != "" {
		h.contactBlock(r, reason)
		SendLocalizedError(w, r, CodeValidation, "error.invalid_input")
		return false
	}
	if !securityMode {
		if field := reportContactFieldError(r); field != "" {
			h.contactBlock(r, "shape")
			sendErrorWithDetails(w, CodeValidation, "Invalid contact field.", map[string]string{"field": field})
			return false
		}
	}
	return true
}

func (h *ServerHandler) reviewAPIContactSubmission(w http.ResponseWriter, r *http.Request, securityMode bool) {
	flags := ""
	if h.contactHoneypotFilled(r) {
		flags = "d"
		if h.contactBlock(r, "honeypot") {
			writeContactBanned(w, r, true)
			return
		}
	} else if !h.validateAPIContactContent(w, r, securityMode) {
		return
	}
	if reason := h.checkContactRate(r, false); reason != "" {
		h.contactFormFailure(w, r, reason, true)
		return
	}
	token := h.issueContactReviewToken(r, flags)
	if token == "" {
		SendLocalizedError(w, r, CodeServerError, "error.server")
		return
	}
	WriteJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "data": map[string]interface{}{
		"review":                contactReviewSummary(r, securityMode),
		"review_token":          token,
		"form_token":            h.issueContactFormToken(r),
		"confirm_after_seconds": h.appConfig.Server.Pages.Contact.Antispam.ReviewMinSeconds,
	}})
}

func contactReviewSummary(r *http.Request, securityMode bool) map[string]string {
	if securityMode {
		return map[string]string{
			"type": "security", "email": httputil.FormTextValue(r, "email"),
			"subject": httputil.FormTextValue(r, "summary"),
		}
	}
	return map[string]string{
		"type": httputil.FormTextValue(r, "type"), "email": httputil.FormTextValue(r, "email"),
		"subject": httputil.FormTextValue(r, "subject"),
	}
}

func (h *ServerHandler) validateAPIContactContent(w http.ResponseWriter, r *http.Request, securityMode bool) bool {
	if reason := h.contactFormTokenFailure(r); reason != "" {
		h.contactFormFailure(w, r, reason, true)
		return false
	}
	if !h.verifyCaptcha(r) {
		h.contactFormFailure(w, r, "captcha", true)
		return false
	}
	if securityMode {
		return true
	}
	typeName := httputil.FormTextValue(r, "type")
	if reason := h.contactContentError(r); reason != "" || (typeName == "abuse" || typeName == "dmca") && !h.validReportedContactURL(r, httputil.FormTextValue(r, "reported_url")) {
		h.contactFormFailure(w, r, "content", true)
		return false
	}
	return true
}

func (h *ServerHandler) confirmAPIContactSubmission(w http.ResponseWriter, r *http.Request, securityID string, securityMode bool) {
	flags, valid := h.validContactReviewToken(r)
	if !valid || !contactBoolValue(httputil.FormTextValue(r, "confirmed")) {
		h.contactBlock(r, "review")
		WriteJSON(w, http.StatusBadRequest, map[string]interface{}{"ok": false, "error": CodeValidation, "message": "Please read the details and confirm", "details": map[string]interface{}{
			"field": "review", "review_token": h.issueContactReviewToken(r, ""),
			"confirm_after_seconds": h.appConfig.Server.Pages.Contact.Antispam.ReviewMinSeconds,
		}})
		return
	}
	h.completeAPIContactSubmission(w, r, flags, securityID, securityMode)
}

func (h *ServerHandler) completeAPIContactSubmission(w http.ResponseWriter, r *http.Request, flags, securityID string, securityMode bool) {
	if flags == "d" {
		if reason := h.contactRateError(r); reason != "" {
			h.contactFormFailure(w, r, reason, true)
			return
		}
		SendOK(w, map[string]interface{}{"message": "Report received successfully"})
		return
	}
	if securityMode {
		h.apiSecurityReportSubmit(w, r, securityID)
		return
	}
	if reason := h.contactRateError(r); reason != "" {
		h.contactFormFailure(w, r, reason, true)
		return
	}
	if h.duplicateContact(r) {
		if h.contactBlock(r, "duplicate") {
			writeContactBanned(w, r, true)
			return
		}
		SendOK(w, map[string]interface{}{"message": "Report received successfully"})
		return
	}
	if err := h.sendReportEmail(r); err != nil {
		h.releaseContactRate(r)
		h.forgetContactDuplicate(r)
		SendLocalizedError(w, r, CodeServerError, "error.server")
		return
	}
	SendOK(w, map[string]interface{}{"message": "Report received successfully"})
}

func reportContactFields() []map[string]interface{} {
	return completeContactFieldDescriptors([]map[string]interface{}{
		{"name": "name", "type": "text", "required": true, "max_length": 100},
		{"name": "email", "type": "email", "required": true, "max_length": 254},
		{"name": "subject", "type": "text", "required": true, "max_length": 200},
		{"name": "message", "type": "textarea", "required": true, "max_length": 5000},
		{"name": "type", "type": "enum", "required": true, "values": []string{"abuse", "dmca", "privacy"}},
		{"name": "reported_url", "type": "url", "required": false, "required_when": map[string]interface{}{"field": "type", "in": []string{"abuse", "dmca"}}, "max_length": 2048},
		{"name": "reason", "type": "enum", "required": false, "required_when": map[string]string{"field": "type", "equals": "abuse"}, "values": []string{"illegal_content", "terms_violation", "harassment", "malware_phishing", "other"}},
		{"name": "copyrighted_work", "type": "textarea", "required": false, "required_when": map[string]string{"field": "type", "equals": "dmca"}, "max_length": 2000},
		{"name": "good_faith", "type": "checkbox", "required": false, "required_when": map[string]string{"field": "type", "equals": "dmca"}},
		{"name": "accuracy", "type": "checkbox", "required": false, "required_when": map[string]string{"field": "type", "equals": "dmca"}},
		{"name": "signature", "type": "text", "required": false, "required_when": map[string]string{"field": "type", "equals": "dmca"}, "max_length": 100},
		{"name": "request_kind", "type": "enum", "required": false, "required_when": map[string]string{"field": "type", "equals": "privacy"}, "values": []string{"access", "export", "deletion", "correction", "opt_out", "other"}},
		{"name": "website", "type": "text", "required": false, "hidden": true, "max_length": 200},
		{"name": "form_token", "type": "hidden", "required": true, "max_length": 128},
		{"name": "step", "type": "hidden", "required": false, "values": []string{"submit", "confirm", "edit"}, "max_length": 10},
		{"name": "review_token", "type": "hidden", "required": false, "max_length": 300},
		{"name": "confirmed", "type": "checkbox", "required": false},
	})
}

func reportContactFieldError(r *http.Request) string {
	if field := contactFieldLengthError(
		httputil.FormTextValue(r, "name"),
		httputil.FormTextValue(r, "email"),
		httputil.FormTextValue(r, "subject"),
		httputil.FormTextValue(r, "message"),
	); field != "" {
		return field
	}
	for _, field := range []struct {
		name  string
		max   int
		value string
	}{{"reported_url", 2048, httputil.FormTextValue(r, "reported_url")}, {"copyrighted_work", 2000, httputil.FormTextValue(r, "copyrighted_work")}, {"signature", 100, httputil.FormTextValue(r, "signature")}} {
		if runeLength(strings.TrimSpace(field.value)) > field.max {
			return field.name
		}
	}
	switch httputil.FormTextValue(r, "reason") {
	case "", "illegal_content", "terms_violation", "harassment", "malware_phishing", "other":
	default:
		return "reason"
	}
	switch httputil.FormTextValue(r, "request_kind") {
	case "", "access", "export", "deletion", "correction", "opt_out", "other":
	default:
		return "request_kind"
	}
	if httputil.FormTextValue(r, "type") == "dmca" && (!contactBoolValue(httputil.FormTextValue(r, "good_faith")) || !contactBoolValue(httputil.FormTextValue(r, "accuracy"))) {
		return "dmca_statements"
	}
	return ""
}

func securityContactAPIFields() []map[string]interface{} {
	return completeContactFieldDescriptors([]map[string]interface{}{
		{"name": "name", "type": "text", "required": true, "max_length": 100},
		{"name": "email", "type": "email", "required": true, "max_length": 254},
		{"name": "researcher_gpg", "type": "text_or_url", "required": false, "max_length": 16384, "max_length_when": []map[string]interface{}{{"prefix": "https://", "max_length": 2048}}},
		{"name": "component", "type": "select_or_text", "required": true, "max_length": 255},
		{"name": "endpoint", "type": "text", "required": false, "max_length": 2048},
		{"name": "severity", "type": "enum", "required": true, "values": []string{"critical", "high", "medium", "low", "informational"}},
		{"name": "summary", "type": "text", "required": true, "max_length": 200},
		{"name": "steps", "type": "textarea", "required": true, "max_length": 10000},
		{"name": "impact", "type": "textarea", "required": true, "max_length": 5000},
		{"name": "suggested_fix", "type": "textarea", "required": false, "max_length": 5000},
		{"name": "cve_requested", "type": "checkbox", "required": false},
		{"name": "disclosure_days", "type": "number", "required": false},
		{"name": "credit_preference", "type": "enum", "required": true, "values": []string{"real_name", "handle", "anonymous", "none"}},
		{"name": "credit_handle", "type": "text", "required": false, "required_when": map[string]string{"field": "credit_preference", "equals": "handle"}, "max_length": 100},
		{"name": "disclosure_agreement", "type": "checkbox", "required": true},
		{"name": "website", "type": "text", "required": false, "hidden": true, "max_length": 200},
		{"name": "form_token", "type": "hidden", "required": true, "max_length": 128},
		{"name": "step", "type": "hidden", "required": false, "values": []string{"submit", "confirm", "edit"}, "max_length": 10},
		{"name": "review_token", "type": "hidden", "required": false, "max_length": 300},
		{"name": "confirmed", "type": "checkbox", "required": false},
	})
}

func completeContactFieldDescriptors(fields []map[string]interface{}) []map[string]interface{} {
	for _, field := range fields {
		if _, exists := field["max_length"]; !exists {
			field["max_length"] = nil
		}
		if _, exists := field["required_when"]; !exists {
			field["required_when"] = nil
		}
		if _, exists := field["max_length_when"]; !exists {
			field["max_length_when"] = nil
		}
	}
	return fields
}

func (h *ServerHandler) renderContactFormValues(w http.ResponseWriter, r *http.Request, reviewToken, message string) {
	contactType := strings.TrimSpace(httputil.FormTextValue(r, "type"))
	if !containsString(h.contactTypes(false), contactType) {
		contactType = ""
	}
	_, fqdn, _ := urlvar.GetURLVars(r)
	h.renderServerTemplate(w, r, "server-contact", map[string]interface{}{
		"ContactEnabled": true,
		"AbuseEmail":     h.publicAbuseEmail(),
		"Robots":         "noindex,nofollow",
		"ReviewMode":     reviewToken != "",
		"ReviewToken":    reviewToken,
		"FormValues":     contactFormValues(r),
		"Message":        message,
		"MessageType":    "error",
		"ContactType":    contactType,
		"ContactTypes":   h.contactTypes(false),
		"FQDN":           fqdn,
	})
}

func contactFormValues(r *http.Request) map[string]string {
	httputil.NormalizeFormValues(r.Form)
	values := make(map[string]string, len(r.Form))
	for key, entries := range r.Form {
		if len(entries) > 0 {
			values[key] = entries[0]
		}
	}
	return values
}

func (h *ServerHandler) sendReportEmail(r *http.Request) error {
	sender, ok := h.emailSvc.(contactEmailSender)
	if !ok {
		return fmt.Errorf("contact email sender is unavailable")
	}
	typeName := strings.ToLower(strings.TrimSpace(httputil.FormTextValue(r, "type")))
	var recipient string
	switch typeName {
	case "abuse", "dmca":
		recipient = strings.TrimSpace(h.appConfig.Server.Contact.Abuse.Email)
	case "privacy":
		recipient = strings.TrimSpace(h.appConfig.Server.Contact.DPO.Email)
	default:
		return fmt.Errorf("unsupported report type")
	}
	if recipient == "" {
		recipient = strings.TrimSpace(h.appConfig.Server.Contact.General.Email)
	}
	if recipient == "" {
		recipient = strings.TrimSpace(h.appConfig.Server.Contact.Admin.Email)
	}
	if recipient == "" {
		return fmt.Errorf("report recipient is unavailable")
	}
	name, email := strings.TrimSpace(httputil.FormTextValue(r, "name")), strings.TrimSpace(httputil.FormTextValue(r, "email"))
	subject := strings.TrimSpace(httputil.FormTextValue(r, "subject"))
	body := fmt.Sprintf("Type: %s\nName: %s\nEmail: %s\n", typeName, name, email)
	for _, key := range []string{"reported_url", "reason", "copyrighted_work", "good_faith", "accuracy", "signature", "request_kind"} {
		if value := strings.TrimSpace(httputil.FormTextValue(r, key)); value != "" {
			body += fmt.Sprintf("%s: %s\n", strings.ReplaceAll(key, "_", " "), value)
		}
	}
	body += "\n" + strings.TrimSpace(httputil.FormTextValue(r, "message"))
	return sender.SendContact(recipient, email, subject, body)
}

func (h *ServerHandler) validReportedContactURL(r *http.Request, value string) bool {
	u, err := url.Parse(strings.TrimSpace(value))
	if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	if !h.allowedContactLinkHost(r, u.Hostname()) {
		return false
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	if path == "/" || path == "/server/contact" || strings.HasPrefix(path, "/api/") || strings.HasPrefix(path, "/server/admin") || h.pathMatches == nil {
		return false
	}
	return h.pathMatches(u.Path)
}
