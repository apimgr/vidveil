package handler

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/common/httputil"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
)

type captchaChallenge struct {
	answerHash [32]byte
	expires    time.Time
}

type captchaRateWindow struct {
	started time.Time
	count   int
}

func (h *ServerHandler) captchaType(r *http.Request) string {
	t := strings.ToLower(strings.TrimSpace(h.appConfig.Server.Pages.Contact.Captcha))
	if urlvar.GlobalResolver().IsOverlayRequest(r) || isTextBrowser(r) || t == "" {
		return "simple"
	}
	return t
}

func (h *ServerHandler) newSimpleCaptcha(r *http.Request) (string, string) {
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", ""
	}
	id := hex.EncodeToString(token[:])
	if httputil.IsHeadRequest(r) {
		// HEAD describes the response size without persisting a usable challenge.
		return id, "10 + 10 = ?"
	}
	question, answerHash, ok := newSimpleCaptchaQuestion()
	if !ok || !h.storeSimpleCaptcha(r, id, answerHash) {
		return "", ""
	}
	return id, question
}

func newSimpleCaptchaQuestion() (string, [32]byte, bool) {
	a, err := rand.Int(rand.Reader, big.NewInt(90))
	if err != nil {
		return "", [32]byte{}, false
	}
	b, err := rand.Int(rand.Reader, big.NewInt(90))
	if err != nil {
		return "", [32]byte{}, false
	}
	left, right := int(a.Int64())+10, int(b.Int64())+10
	operator := "+"
	choice, err := rand.Int(rand.Reader, big.NewInt(2))
	if err != nil {
		return "", [32]byte{}, false
	}
	if choice.Int64() == 1 {
		operator = "-"
		if right > left {
			left, right = right, left
		}
	}
	answerValue := left + right
	if operator == "-" {
		answerValue = left - right
	}
	answer := sha256.Sum256([]byte(strconv.Itoa(answerValue)))
	question := strconv.Itoa(left) + " " + operator + " " + strconv.Itoa(right) + " = ?"
	return question, answer, true
}

func (h *ServerHandler) storeSimpleCaptcha(r *http.Request, id string, answer [32]byte) bool {
	now := time.Now()
	if h.db != nil {
		if err := h.db.Write(r.Context(), func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(r.Context(), `DELETE FROM captcha_challenges WHERE expires_at <= ?`, now); err != nil {
				return err
			}
			_, err := tx.ExecContext(r.Context(), `INSERT INTO captcha_challenges (id, answer_hash, expires_at) VALUES (?, ?, ?)`, id, hex.EncodeToString(answer[:]), now.Add(10*time.Minute))
			return err
		}); err != nil {
			return false
		}
		return true
	}
	h.captchaMu.Lock()
	if h.captchaAnswers == nil {
		h.captchaAnswers = make(map[string]captchaChallenge)
	}
	for key, value := range h.captchaAnswers {
		if now.After(value.expires) {
			delete(h.captchaAnswers, key)
		}
	}
	if len(h.captchaAnswers) >= 10000 {
		h.captchaMu.Unlock()
		return false
	}
	h.captchaAnswers[id] = captchaChallenge{answerHash: answer, expires: now.Add(10 * time.Minute)}
	h.captchaMu.Unlock()
	return true
}

func (h *ServerHandler) verifyCaptcha(r *http.Request) bool {
	if urlvar.GlobalResolver().IsOverlayRequest(r) {
		if httputil.FormTextValue(r, "captcha_response") != "" ||
			httputil.FormTextValue(r, "g-recaptcha-response") != "" ||
			httputil.FormTextValue(r, "h-captcha-response") != "" {
			return false
		}
		if httputil.FormTextValue(r, "captcha_id") == "" || httputil.FormTextValue(r, "captcha_answer") == "" {
			return false
		}
		return h.verifySimpleCaptcha(r)
	}
	if providerToken := strings.TrimSpace(httputil.FormTextValue(r, "captcha_response")); providerToken != "" {
		switch h.captchaType(r) {
		case "recaptcha":
			r.Form.Set("g-recaptcha-response", providerToken)
		case "hcaptcha":
			r.Form.Set("h-captcha-response", providerToken)
		default:
			return false
		}
	}
	if strings.TrimSpace(httputil.FormTextValue(r, "g-recaptcha-response")) != "" {
		return h.verifyRemoteCaptcha(r, "https://www.google.com/recaptcha/api/siteverify", "g-recaptcha-response", true)
	}
	if strings.TrimSpace(httputil.FormTextValue(r, "h-captcha-response")) != "" {
		return h.verifyRemoteCaptcha(r, "https://api.hcaptcha.com/siteverify", "h-captcha-response", false)
	}
	if httputil.FormTextValue(r, "captcha_id") != "" && httputil.FormTextValue(r, "captcha_answer") != "" {
		return h.verifySimpleCaptcha(r)
	}
	switch h.captchaType(r) {
	case "simple":
		return h.verifySimpleCaptcha(r)
	case "recaptcha":
		return h.verifyRemoteCaptcha(r, "https://www.google.com/recaptcha/api/siteverify", "g-recaptcha-response", true)
	case "hcaptcha":
		return h.verifyRemoteCaptcha(r, "https://api.hcaptcha.com/siteverify", "h-captcha-response", false)
	default:
		return false
	}
}

func (h *ServerHandler) verifySimpleCaptcha(r *http.Request) bool {
	now := time.Now()
	if !h.allowSimpleCaptchaAttempt(r, now) {
		return false
	}
	id := httputil.FormTextValue(r, "captcha_id")
	challenge, ok := h.consumeSimpleCaptcha(id)
	answer := strings.TrimSpace(httputil.FormTextValue(r, "captcha_answer"))
	if h.db != nil {
		return h.verifyStoredSimpleCaptcha(r, id, answer)
	}
	if !ok || now.After(challenge.expires) {
		return false
	}
	return simpleCaptchaAnswerMatches(challenge.answerHash[:], answer)
}

func (h *ServerHandler) allowSimpleCaptchaAttempt(r *http.Request, now time.Time) bool {
	clientIP := urlvar.ResolveClientIP(r)
	h.captchaMu.Lock()
	defer h.captchaMu.Unlock()
	if h.captchaAttempts == nil {
		h.captchaAttempts = make(map[string]captchaRateWindow)
	}
	for ip, current := range h.captchaAttempts {
		if now.Sub(current.started) >= 10*time.Minute {
			delete(h.captchaAttempts, ip)
		}
	}
	window := h.captchaAttempts[clientIP]
	if now.Sub(window.started) >= 10*time.Minute {
		window = captchaRateWindow{started: now}
	}
	window.count++
	h.captchaAttempts[clientIP] = window
	return window.count <= 10
}

func (h *ServerHandler) consumeSimpleCaptcha(id string) (captchaChallenge, bool) {
	h.captchaMu.Lock()
	defer h.captchaMu.Unlock()
	challenge, ok := h.captchaAnswers[id]
	delete(h.captchaAnswers, id)
	return challenge, ok
}

func (h *ServerHandler) verifyStoredSimpleCaptcha(r *http.Request, id, answer string) bool {
	var hash string
	var expires time.Time
	err := h.db.Write(r.Context(), func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(r.Context(), `SELECT answer_hash, expires_at FROM captcha_challenges WHERE id = ?`, id).Scan(&hash, &expires); err != nil {
			return err
		}
		result, err := tx.ExecContext(r.Context(), `DELETE FROM captcha_challenges WHERE id = ?`, id)
		if err != nil {
			return err
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if rows != 1 {
			return sql.ErrNoRows
		}
		return nil
	})
	if err != nil || time.Now().After(expires) {
		return false
	}
	stored, err := hex.DecodeString(hash)
	return err == nil && len(stored) == sha256.Size && simpleCaptchaAnswerMatches(stored, answer)
}

func simpleCaptchaAnswerMatches(expected []byte, answer string) bool {
	supplied := sha256.Sum256([]byte(answer))
	return subtle.ConstantTimeCompare(expected, supplied[:]) == 1
}

func (h *ServerHandler) verifyRemoteCaptcha(r *http.Request, endpoint, responseField string, includeRemoteIP bool) bool {
	cfg := h.appConfig.Server.Pages.Contact
	response := strings.TrimSpace(httputil.FormTextValue(r, responseField))
	if response == "" || cfg.CaptchaSecretKey == "" {
		return false
	}
	form := url.Values{"secret": {cfg.CaptchaSecretKey}, "response": {response}}
	if includeRemoteIP {
		form.Set("remoteip", urlvar.ResolveClientIP(r))
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var result struct {
		Success bool `json:"success"`
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&result) == nil && result.Success
}

func (h *ServerHandler) captchaTemplateData(r *http.Request) map[string]interface{} {
	typeName := h.captchaType(r)
	data := map[string]interface{}{"CaptchaType": typeName}
	if httputil.IsHeadRequest(r) {
		return data
	}
	switch typeName {
	case "simple":
		id, question := h.newSimpleCaptcha(r)
		data["CaptchaID"] = id
		data["CaptchaQuestion"] = question
	case "recaptcha", "hcaptcha":
		data["CaptchaSiteKey"] = h.appConfig.Server.Pages.Contact.CaptchaSiteKey
		id, question := h.newSimpleCaptcha(r)
		data["CaptchaFallbackID"] = id
		data["CaptchaFallbackQuestion"] = question
	}
	return data
}

func (h *ServerHandler) apiCaptchaDescriptor(r *http.Request) map[string]interface{} {
	typeName := h.captchaType(r)
	descriptor := map[string]interface{}{"provider": typeName}
	if typeName == "simple" {
		id, question := h.newSimpleCaptcha(r)
		descriptor["challenge_id"] = id
		descriptor["question"] = i18n.Translate(i18n.DetectLocale(r), "contact.captcha_question") + ": " + question
	} else {
		descriptor["site_key"] = h.appConfig.Server.Pages.Contact.CaptchaSiteKey
		id, question := h.newSimpleCaptcha(r)
		descriptor["fallback"] = map[string]interface{}{"provider": "simple", "challenge_id": id, "question": i18n.Translate(i18n.DetectLocale(r), "contact.captcha_question") + ": " + question}
	}
	return descriptor
}

func CaptchaCSPOrigins(cfg config.ServerContactPagesConfig, r *http.Request) (scripts, frames, connections []string) {
	if r == nil || !strings.HasSuffix(strings.TrimRight(r.URL.Path, "/"), "/server/contact") || detectResponseFormat(r) == "application/json" {
		return nil, nil, nil
	}
	if urlvar.GlobalResolver().IsOverlayRequest(r) || isTextBrowser(r) {
		return nil, nil, nil
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Captcha)) {
	case "recaptcha":
		return []string{"https://www.google.com", "https://www.gstatic.com"}, []string{"https://www.google.com"}, []string{"https://www.google.com"}
	case "hcaptcha":
		return []string{"https://hcaptcha.com", "https://*.hcaptcha.com"}, []string{"https://hcaptcha.com", "https://*.hcaptcha.com"}, []string{"https://hcaptcha.com", "https://*.hcaptcha.com"}
	default:
		return nil, nil, nil
	}
}
