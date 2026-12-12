package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func mockAccountPage(t *testing.T, f func(string, int, string) ([]byte, error)) {
	t.Helper()
	old := readAccountPage
	readAccountPage = func(ctx context.Context, c string, n int, p string) ([]byte, error) {
		if f == nil {
			return nil, errors.New("offline test")
		}
		return f(c, n, p)
	}
	t.Cleanup(func() { readAccountPage = old })
}

const fixtureToken = "fixture-session-token"

func fixturePage(email string, index int) []byte {
	return []byte(fmt.Sprintf(`<html>unrelated@example.org<script>window.WIZ_global_data = {"SNlM0e":"%s","QrtxK":"%d","oPEP7c":%q,"alt":{"oPEP7c":"wrong@example.org"}};</script></html>`, fixtureToken, index, email))
}

func TestSignedInEmailUsesSelectedSession(t *testing.T) {
	page := fixturePage("User+Tag@Example.org", 2)
	got, err := signedInEmail(page, fixtureToken, 2)
	if err != nil || got != "user+tag@example.org" {
		t.Fatalf("email %q: %v", got, err)
	}
	if _, err = signedInEmail(page, fixtureToken, 1); !errors.Is(err, errWrongAccountIndex) {
		t.Fatal("accepted wrong user index")
	}
	for _, body := range [][]byte{
		fixturePage("Name <wrong@example.org>", 0), fixturePage("not an address", 0),
		[]byte(`{"oPEP7c":"wrong@example.org"}`), []byte(`window.WIZ_global_data={"oPEP7c":"other@example.org"}`),
		[]byte(`window.WIZ_global_data={"SNlM0e":"other-token","oPEP7c":"wrong@example.org"}`),
	} {
		if value, _ := signedInEmail(body, fixtureToken, 0); value != "" {
			t.Fatal("accepted unrelated email")
		}
	}
	if value, _ := signedInEmail(page, "", 2); value != "" {
		t.Fatal("accepted anonymous page")
	}
	escaped := []byte(`window.WIZ_global_data = {"SNlM0e":"fixture-session-token","oPEP7c":"name\u0040example.org","QrtxK":0};`)
	if got, err := signedInEmail(escaped, fixtureToken, 0); got != "name@example.org" || err != nil {
		t.Fatalf("escaped: %q %v", got, err)
	}
}

func TestAccountEmailLegacyMigration(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("CREATE TABLE accounts (label TEXT); INSERT INTO accounts VALUES ('manual@example.org')"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = ensureAccountEmail(db); err != nil {
			t.Fatal(err)
		}
	}
	var label, email string
	if err = db.QueryRow("SELECT label,email FROM accounts").Scan(&label, &email); err != nil || label != "manual@example.org" || email != "" {
		t.Fatal("old labels must remain unverified")
	}
}

func TestEmailImportDuplicateAndReplacementGuard(t *testing.T) {
	resetSeedState(t)
	var calls int
	mockAccountPage(t, func(c string, n int, p string) ([]byte, error) {
		calls++
		switch extractSAPISID(c) {
		case "offline":
			return nil, errors.New("no connection")
		case "missing":
			return fixturePage("", n), nil
		case "wrong":
			return fixturePage("someone@example.org", n), nil
		}
		return fixturePage(fmt.Sprintf("User%d@example.org", n), n), nil
	})
	const payload = `{"label":"custom","note":"keep","authuser":2,"cookie":"SAPISID=fake-private-value; OSID=x"}`
	r := cookieManagerRequest(t, http.MethodPost, "", payload, 200)
	id := int64(r["id"].(float64))
	path := "/" + strconv.FormatInt(id, 10)
	if a := accountByID(id); a.Email != "user2@example.org" || a.AuthUser != 2 || a.Note != "keep" || a.Label != "custom" {
		t.Fatal("wrong stored identity")
	}
	dup := cookieManagerRequest(t, http.MethodPost, "", strings.Replace(payload, "fake-private-value", "other", 1), 409)
	if dup["existing_id"] != r["id"] {
		t.Fatal("duplicate not linked")
	}
	cookieManagerRequest(t, http.MethodPost, "", strings.Replace(payload, `"authuser":2`, `"authuser":0`, 1), 200)
	if total, _ := accountCount(); total != 2 {
		t.Fatalf("want two distinct accounts, got %d", total)
	}
	before := calls
	cookieManagerRequest(t, http.MethodPost, path+"/check", "", 200)
	if calls != before+1 {
		t.Fatalf("check made %d page requests", calls-before)
	}
	for _, tc := range []struct {
		raw    string
		status int
	}{
		{`{"cookie":"SAPISID=wrong","note":"oops"}`, 409}, {`{"cookie":"SAPISID=offline"}`, 422},
		{`{"cookie":"SAPISID=missing"}`, 422}, {`{"authuser":0}`, 409},
	} {
		cookieManagerRequest(t, http.MethodPatch, path, tc.raw, tc.status)
		if a := accountByID(id); a.Note != "keep" || extractSAPISID(a.Cookie) != "fake-private-value" || a.AuthUser != 2 {
			t.Fatal("rejected update changed account")
		}
	}
	if _, err := accountSync("custom", 2, "SAPISID=wrong; OSID=x"); !errors.Is(err, errDifferentEmail) {
		t.Fatal("extension bypassed guard")
	}
	cookieManagerRequest(t, http.MethodPatch, path, `{"cookie":"SAPISID=another-private-value; OSID=x"}`, 200)
	if a := accountByID(id); a.Email != "user2@example.org" || extractSAPISID(a.Cookie) != "another-private-value" {
		t.Fatal("matching replacement failed")
	}
}

func TestEmailBackfillDoesNotChangeAccountHealth(t *testing.T) {
	resetSeedState(t)
	_, proxyID := withTwoProxies(t, true)
	mockAccountPage(t, func(c string, n int, p string) ([]byte, error) {
		if p != "http://127.0.0.1:1" {
			t.Fatalf("unexpected route %q", p)
		}
		if strings.Contains(c, "offline") {
			return nil, errMissingXSRFToken
		}
		return fixturePage("team@example.org", n), nil
	})
	id := addTestAccount(t, "custom")
	bindAccountProxy(id, proxyID)
	_ = accountSetStatus(id, "disabled")
	markAccountResult(id, false, "original")
	path := "/" + strconv.FormatInt(id, 10)
	r := cookieManagerRequest(t, http.MethodPost, path+"/email", "", 200)
	a := accountByID(id)
	if r["ok"] != true || a.Email != "team@example.org" || a.FailCount != 1 || a.LastError != "original" || a.LastOkAt != 0 || a.Status != "disabled" {
		t.Fatal("backfill changed health")
	}
	other := addTestAccount(t, "offline")
	bindAccountProxy(other, proxyID)
	r = cookieManagerRequest(t, http.MethodPost, "/"+strconv.FormatInt(other, 10)+"/email", "", 200)
	if r["ok"] != false || accountByID(other).FailCount != 0 {
		t.Fatal("email failure affected health")
	}
	stale := *a
	stale.Cookie = "SAPISID=stale"
	if err := saveDetectedEmail(stale, "stale@example.org"); !errors.Is(err, errAccountChanged) {
		t.Fatal("stale login overwrote account")
	}
}

func TestConcurrentEmailImports(t *testing.T) {
	resetSeedState(t)
	mockAccountPage(t, func(c string, n int, p string) ([]byte, error) {
		time.Sleep(5 * time.Millisecond)
		return fixturePage("same@example.org", 0), nil
	})
	var wg sync.WaitGroup
	codes := make(chan int, 3)
	for i := range cap(codes) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body, _ := json.Marshal(map[string]any{"cookie": fmt.Sprintf("SAPISID=fixture-%d; OSID=x", i)})
			w := httptest.NewRecorder()
			handleAdminCookies(w, httptest.NewRequest("POST", "/admin/api/cookies", strings.NewReader(string(body))))
			codes <- w.Code
		}()
	}
	wg.Wait()
	close(codes)
	n := map[int]int{}
	for status := range codes {
		n[status]++
	}
	if n[200] != 1 || n[409] != 2 {
		t.Fatalf("unexpected import results: %v", n)
	}
}

func TestEmailFollowsAccountAfterBrowserReordersLogins(t *testing.T) {
	resetSeedState(t)
	mockAccountPage(t, func(c string, n int, _ string) ([]byte, error) {
		if extractSAPISID(c) == "new" && n == 0 {
			return fixturePage("another@example.org", 0), nil
		}
		return fixturePage("same@example.org", n), nil
	})
	result := cookieManagerRequest(t, http.MethodPost, "", `{"label":"keep","cookie":"SAPISID=old; OSID=x"}`, 200)
	path := "/" + strconv.Itoa(int(result["id"].(float64)))
	cookieManagerRequest(t, http.MethodPatch, path, `{"cookie":"SAPISID=new; OSID=x"}`, 409)
	d := cookieManagerRequest(t, http.MethodPatch, path, `{"cookie":"SAPISID=new; OSID=x","authuser":1}`, 200)
	a := d["item"].(map[string]any)
	if a["email"] != "same@example.org" || a["authuser"] != float64(1) || a["label"] != "keep" {
		t.Fatal("account index and email were not updated together")
	}
}

func TestEmailPendingThenFilledFromOneLoginCheck(t *testing.T) {
	resetSeedState(t)
	calls := 0
	mockAccountPage(t, func(c string, n int, _ string) ([]byte, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("offline")
		}
		return fixturePage("verified@example.org", 0), nil
	})
	res := cookieManagerRequest(t, http.MethodPost, "", `{"label":"manual","cookie":"SAPISID=pending; OSID=x"}`, 200)
	if res["item"].(map[string]any)["email"] != "" {
		t.Fatal("unverified label stored as email")
	}
	path := "/" + strconv.Itoa(int(res["id"].(float64)))
	d := cookieManagerRequest(t, http.MethodPost, path+"/check", "", 200)
	item := d["item"].(map[string]any)
	if calls != 2 || item["email"] != "verified@example.org" || item["label"] != "manual" || d["ok"] != true {
		t.Fatal("missing email on check")
	}
	cookieManagerRequest(t, http.MethodPost, "", `{"cookie":"SAPISID=pending; OSID=x"}`, 409)
	if calls != 2 {
		t.Fatal("duplicate session should be detected locally")
	}
}

func TestEmailImportUsesAndKeepsStrictRoute(t *testing.T) {
	resetSeedState(t)
	_, id := withTwoProxies(t, true)
	mockAccountPage(t, func(c string, n int, p string) ([]byte, error) {
		if p != "http://127.0.0.1:1" {
			t.Fatal("wrong proxy")
		}
		return fixturePage("test@example.org", n), nil
	})
	r := cookieManagerRequest(t, http.MethodPost, "", `{"cookie":"SAPISID=single; OSID=x"}`, 200)
	if r["item"].(map[string]any)["proxy_id"] != float64(id) {
		t.Fatal("lost initial binding")
	}
}
