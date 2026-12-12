package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func cookieManagerRequest(t *testing.T, method, path, body string, want int) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, "/admin/api/cookies"+path, strings.NewReader(body))
	if path == "" {
		handleAdminCookies(w, r)
	} else {
		handleAdminCookieItem(w, r)
	}
	if w.Code != want {
		t.Fatalf("%s %s: HTTP %d, want %d", method, path, w.Code, want)
	}
	for _, secret := range []string{"fake-private-value", "another-private-value", "SID=fixture"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatal("account response included unmasked credential")
		}
	}
	var data map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestCookieManagerMutationReturnsSingleMaskedItem(t *testing.T) {
	mockAccountPage(t, nil)
	resetSeedState(t)
	res := cookieManagerRequest(t, http.MethodPost, "", `{"label":"work","note":"A","cookie":"SAPISID=fake-private-value; SID=fixture; OSID=1","authuser":2}`, 200)
	id := int64(res["id"].(float64))
	path := "/" + strconv.FormatInt(id, 10)
	if item := res["item"].(map[string]any); item["authuser"] != float64(2) || item["note"] != "A" || item["cookie"] != nil {
		t.Fatal("bad import summary")
	}
	other := addTestAccount(t, "other")
	proxyID, _ := withTwoProxies(t, true)
	bindAccountProxy(id, proxyID)
	markAccountResult(id, true, "")
	markAccountResult(id, false, "test")
	note1PSIDTSAttempt(id, errors.New("HTTP 401"))
	t.Cleanup(func() { psidtsMu.Lock(); delete(psidtsLastAt, id); delete(psidtsStatus, id); psidtsMu.Unlock() })
	item := cookieManagerRequest(t, http.MethodGet, path, "", 200)["item"].(map[string]any)
	if item["rotation"] != "rejected" || item["health"] != "dead" {
		t.Fatal("missing renewal failure")
	}
	// 任何字段无效都不能部分保存。
	for _, body := range []string{`{"proxy_id":0,"authuser":10}`, `{"note":"B","cookie":"SID=fixture"}`, `{"label":"x","status":"bad"}`, `{"label":"x","proxy_id":-1}`} {
		cookieManagerRequest(t, http.MethodPatch, path, body, 400)
	}
	if a := accountByID(id); a.ProxyID != proxyID || a.Label != "work" || a.Note != "A" || a.AuthUser != 2 {
		t.Fatal("partial patch")
	}
	for range 2 {
		item = cookieManagerRequest(t, http.MethodPatch, path, `{"note":"C","status":"disabled"}`, 200)["item"].(map[string]any)
		if item["status"] != "disabled" || item["note"] != "C" || item["fail_count"] != float64(1) {
			t.Fatal("patch not idempotent")
		}
	}
	item = cookieManagerRequest(t, http.MethodPatch, path, `{"cookie":"SAPISID=another-private-value; SID=fixture; OSID=1"}`, 200)["item"].(map[string]any)
	a := accountByID(id)
	if a.ID != id || a.Label != "work" || a.Note != "C" || a.ProxyID != proxyID || a.AuthUser != 2 || a.Status != "disabled" || extractSAPISID(a.Cookie) != "another-private-value" {
		t.Fatal("replacing cookie changed identity or account settings")
	}
	if a.LastOkAt != 0 || a.LastError != "" || a.FailCount != 0 || item["rotation"] != "" {
		t.Fatal("stale health survived replacement")
	}
	if a := accountByID(other); a.Status != "enabled" || a.Note != "" {
		t.Fatal("unrelated account changed")
	}
	d := cookieManagerRequest(t, http.MethodPost, path+"/toggle", "", 200)
	if d["status"] != "enabled" || d["item"].(map[string]any)["health"] != "unknown" {
		t.Fatal("legacy toggle response missing")
	}
	cookieManagerRequest(t, http.MethodDelete, path, "", 200)
	cookieManagerRequest(t, http.MethodPatch, path, `{"note":"gone"}`, 404)
	cookieManagerRequest(t, http.MethodPost, path+"/check", "", 404)
}

func TestCookieManagerBusyProxyIsNotAuthFailure(t *testing.T) {
	a, _ := withTwoProxies(t, true)
	id := addTestAccount(t, "blocked")
	bindAccountProxy(id, a)
	path := "/" + strconv.FormatInt(id, 10)
	note1PSIDTSAttempt(id, errors.New("HTTP 403"))
	t.Cleanup(func() { psidtsMu.Lock(); delete(psidtsLastAt, id); delete(psidtsStatus, id); psidtsMu.Unlock() })
	d := cookieManagerRequest(t, http.MethodPost, path+"/check", "", 200)
	item := d["item"].(map[string]any)
	if d["ok"] != false || !strings.Contains(d["detail"].(string), "concurrent") || item["fail_count"] != float64(0) || item["rotation"] != "rejected" {
		t.Fatal("expected separate sign-in and proxy states")
	}
	note1PSIDTSAttempt(id, errors.New("HTTP 429"))
	if state, _ := rotationStatus(id); state != "limited" {
		t.Fatal("429 should not be an auth warning")
	}
	note1PSIDTSAttempt(id, nil)
	if state, _ := rotationStatus(id); state != "ok" {
		t.Fatal("success should clear warning")
	}
}
