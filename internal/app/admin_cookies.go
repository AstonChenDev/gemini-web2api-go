package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// keyCookieWants 是判断一条 cookie 是否"复制全了"要看的关键项。
//
// 抓包实测浏览器每次发往 gemini.google.com 的有 30 个 cookie，其中 16 个是
// 每请求必带的登录态项。这里只挑最能反映"复制全没全"的几个来展示，不是说
// 别的不重要 —— 我们把整串原样转发，少一个就是少发一个。
var keyCookieWants = []string{"SID", "HSID", "SSID", "APISID", "SAPISID",
	"__Secure-1PSID", "__Secure-1PSIDTS", "__Secure-1PAPISID", "__Secure-1PSIDCC", "OSID"}

// cookieAcctView 是账号的脱敏视图：**不含完整 cookie 值**，只回状态摘要。
// 凭证没必要从服务端再发回浏览器一次（跟旧 handleAdminCookie 同原则）。
func cookieAcctView(a CookieAccount) map[string]interface{} {
	rotation, rotatedAt := rotationStatus(a.ID)
	names := cookieNames(a.Cookie)
	nameSet := map[string]bool{}
	for _, n := range names {
		nameSet[n] = true
	}
	var key []string
	for _, w := range keyCookieWants {
		if nameSet[w] {
			key = append(key, w)
		}
	}
	tail := ""
	if s := extractSAPISID(a.Cookie); len(s) >= 4 {
		tail = s[len(s)-4:]
	}
	// health 是给面板标红用的派生健康度（#18）。判据用 fail_count：markAccountResult
	// 成功会把它清零、失败才 +1，而且只有 401/403 才算失败（见 markCookieByStatus），
	// 所以 fail_count>0 就是「当前鉴权在失败」= 多半 cookie 过期了，直接标红提示重导。
	//   dead     鉴权失败中（红）—— 不管启用还是被自动停用，只要 fail_count>0
	//   disabled 用户手动停用且没有失败记录（灰）
	//   unknown  还没成功用过/检测过（待检测）
	//   ok       在用、没失败（绿）
	health := "ok"
	switch {
	case a.FailCount > 0:
		health = "dead"
	case a.Status != "enabled":
		health = "disabled"
	case a.LastOkAt == 0:
		health = "unknown"
	}
	return map[string]interface{}{
		"id":           a.ID,
		"label":        a.Label,
		"email":        a.Email,
		"status":       a.Status,
		"health":       health,
		"rotation":     rotation,
		"rotation_at":  rotatedAt,
		"note":         a.Note,
		"created_at":   a.CreatedAt,
		"last_used_at": a.LastUsedAt,
		"last_ok_at":   a.LastOkAt,
		"last_error":   a.LastError,
		"fail_count":   a.FailCount,
		"cookie_count": len(names),
		"key_cookies":  key,
		"sapisid_tail": tail,
		"has_1psidts":  nameSet["__Secure-1PSIDTS"],
		"has_osid":     nameSet["OSID"],
		"proxy_id":     a.ProxyID,
		"proxy_name":   proxyNameByID(a.ProxyID),
		"authuser":     a.AuthUser,
	}
}

// handleAdminCookies — GET 列出池 / POST 新增一条。
func handleAdminCookies(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		accts := accountList()
		items := make([]map[string]interface{}, 0, len(accts))
		for _, a := range accts {
			items = append(items, cookieAcctView(a))
		}
		total, enabled := accountCount()
		writeJSON(w, 200, map[string]interface{}{
			"items": items, "total": total, "enabled": enabled,
		})
	case http.MethodPost:
		var p struct {
			Label  string `json:"label"`
			Cookie string `json:"cookie"`
			Note   string `json:"note"`
			// 浏览器多号登录时的账号序号（/u/N），不传 = 0
			AuthUser int `json:"authuser"`
		}
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &p); err != nil {
			writeJSON(w, 400, map[string]string{"error": "bad json"})
			return
		}
		// 先校验再插，免得插进去一条序号不合法的半成品
		if p.AuthUser < 0 || p.AuthUser > maxAuthUser {
			writeJSON(w, 400, map[string]string{"error": fmt.Sprintf("账号序号要在 0..%d 之间", maxAuthUser)})
			return
		}
		c, err := validatePanelCookie(p.Label, p.Cookie)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		id, err := importAccount(r.Context(), CookieAccount{Cookie: c, AuthUser: p.AuthUser, Label: p.Label, Note: p.Note})
		if err != nil {
			writeEmailError(w, err)
			return
		}
		logf("[cookies] 新增账号 #%d label=%q authuser=%d", id, strings.TrimSpace(p.Label), p.AuthUser)
		writeCookieResult(w, id, map[string]any{"id": id})
	default:
		writeJSON(w, 405, map[string]string{"error": "method not allowed"})
	}
}

func writeEmailError(w http.ResponseWriter, err error) {
	var duplicate *duplicateAccountError
	switch {
	case errors.As(err, &duplicate):
		writeJSON(w, 409, map[string]any{"error": err.Error(), "code": "duplicate_account", "existing_id": duplicate.id})
	case errors.Is(err, errWrongAccountIndex), errors.Is(err, errDifferentEmail), errors.Is(err, errAccountChanged):
		writeJSON(w, 409, map[string]string{"error": err.Error(), "code": "identity_mismatch"})
	case errors.Is(err, errUnverifiedEmail):
		writeJSON(w, 422, map[string]string{"error": err.Error(), "code": "email_unverified"})
	default:
		writeJSON(w, 500, map[string]string{"error": "account update failed"})
	}
}

// 返回更新后的单行摘要，前端无需重拉全池。保留原有顶层字段供旧客户端使用。
func writeCookieResult(w http.ResponseWriter, id int64, result map[string]any) {
	if a := accountByID(id); a != nil {
		result["item"] = cookieAcctView(*a)
	}
	writeJSON(w, http.StatusOK, result)
}

func handleAdminCookieItem(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/admin/api/cookies/"), "/")
	rawID, action, _ := strings.Cut(rest, "/")
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, 400, map[string]string{"error": "bad id"})
		return
	}
	if action != "" && r.Method != http.MethodPost {
		writeJSON(w, 405, map[string]string{"error": "method not allowed"})
		return
	}
	a := accountByID(id)
	if a == nil {
		writeJSON(w, 404, map[string]string{"error": "account not found"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, 200, map[string]any{"item": cookieAcctView(*a)})
	case http.MethodDelete:
		if err := accountDelete(id); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		logf("[cookies] 删除账号 #%d", id)
		writeJSON(w, 200, map[string]bool{"ok": true})
	case http.MethodPost:
		switch action {
		case "check", "email":
			c := checkAccountLogin(r.Context(), *a, action == "email")
			writeCookieResult(w, id, map[string]any{
				"ok": c.OK, "detail": c.Detail, "proxy_name": c.ProxyName, "took_ms": c.TookMs,
			})
		case "rotate":
			iv, names, err := rotateAccount(*a)
			if err != nil {
				writeCookieResult(w, id, map[string]any{"ok": false, "detail": err.Error()})
				return
			}
			detail := "保活成功"
			if len(names) > 0 {
				detail = "保活成功，刷新了 " + strings.Join(names, ", ")
			}
			writeCookieResult(w, id, map[string]any{
				"ok": true, "detail": detail, "refreshed": names, "next_sec": int(iv.Seconds()),
			})
		case "toggle":
			next := "enabled"
			if a.Status == "enabled" {
				next = "disabled"
			}
			if err := accountSetStatus(id, next); err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			writeCookieResult(w, id, map[string]any{"status": next})
		default:
			writeJSON(w, 400, map[string]string{"error": "unknown action"})
		}
	case http.MethodPatch:
		patchCookieAccount(w, r, *a)
	default:
		writeJSON(w, 405, map[string]string{"error": "method not allowed"})
	}
}

// 所有字段先验证再用一条 UPDATE 修改，失败时不留下部分变更。
// 换凭证须显式提交 cookie，不改变未指定的启停状态、绑定、标签或历史请求归属。
func patchCookieAccount(w http.ResponseWriter, r *http.Request, a CookieAccount) {
	var p struct {
		Label    *string `json:"label"`
		Note     *string `json:"note"`
		Status   *string `json:"status"`
		AuthUser *int    `json:"authuser"`
		ProxyID  *int64  `json:"proxy_id"`
		Cookie   *string `json:"cookie"`
	}
	fail := func(msg string) { writeJSON(w, 400, map[string]string{"error": msg}) }
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil || json.Unmarshal(body, &p) != nil {
		fail("bad json")
		return
	}
	var fields []string
	var args []any
	set := func(name string, value any) {
		fields = append(fields, name+"=?")
		args = append(args, value)
	}
	if p.ProxyID != nil {
		if *p.ProxyID < 0 || (*p.ProxyID > 0 && !proxyExists(*p.ProxyID)) {
			fail("proxy not found")
			return
		}
		set("proxy_id", *p.ProxyID)
	}
	if p.AuthUser != nil {
		if *p.AuthUser < 0 || *p.AuthUser > maxAuthUser {
			fail(fmt.Sprintf("账号序号要在 0..%d 之间", maxAuthUser))
			return
		}
		set("authuser", *p.AuthUser)
	}
	if p.Status != nil {
		if *p.Status != "enabled" && *p.Status != "disabled" {
			fail("invalid status")
			return
		}
		set("status", *p.Status)
	}
	if p.Label != nil {
		set("label", strings.TrimSpace(*p.Label))
	}
	if p.Note != nil {
		set("note", strings.TrimSpace(*p.Note))
	}
	cookie, authuser, proxyID := a.Cookie, a.AuthUser, a.ProxyID
	if p.AuthUser != nil {
		authuser = *p.AuthUser
	}
	if p.ProxyID != nil {
		proxyID = *p.ProxyID
	}
	if p.Cookie != nil {
		c, err := validatePanelCookie(a.Label, *p.Cookie)
		if err != nil {
			fail(err.Error())
			return
		}
		cookie = c
	}
	replaced := cookie != a.Cookie || authuser != a.AuthUser
	where := " WHERE id=?"
	argsWhere := []any{a.ID}
	if replaced {
		email, err := verifyReplacement(r.Context(), a, cookie, authuser, proxyID)
		if err != nil {
			writeEmailError(w, err)
			return
		}
		emailWriteMu.Lock()
		defer emailWriteMu.Unlock()
		if a.Email == "" {
			if err := checkDuplicateEmail(email, a.ID); err != nil {
				writeEmailError(w, err)
				return
			}
		}
		if cookie != a.Cookie {
			set("cookie", cookie)
		}
		set("email", email)
		set("fail_count", 0)
		set("last_ok_at", 0)
		set("last_error", "")
		// 核验期间如果原账号已被更换，不使用旧快照提交。
		where += " AND cookie=? AND authuser=? AND email=?"
		argsWhere = append(argsWhere, a.Cookie, a.AuthUser, a.Email)
	}
	if len(fields) > 0 {
		res, err := getDB().Exec("UPDATE accounts SET "+strings.Join(fields, ", ")+where, append(args, argsWhere...)...)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "account update failed"})
			return
		}
		if n, _ := res.RowsAffected(); replaced && n != 1 {
			writeEmailError(w, errAccountChanged)
			return
		}
	}
	if replaced {
		clearRotationStatus(a.ID)
		invalidateXSRF(a.Cookie)
	}
	writeCookieResult(w, a.ID, map[string]any{"ok": true})
}

// handleAdminCookieSync — POST /admin/api/cookies/sync，给浏览器扩展定时推 cookie。
//
// body: {"label":"me@gmail.com","authuser":0,"cookie":<串或扩展导出的 JSON 数组>}
// cookie 字段可以是字符串，也可以直接是 JSON 数组/对象（扩展里省得再 stringify 一层）。
// 鉴权跟其它 admin 接口一样，扩展用 Authorization: Bearer <admin_token>。
func handleAdminCookieSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, 405, map[string]string{"error": "method not allowed"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "bad body"})
		return
	}
	var p struct {
		Label    string          `json:"label"`
		AuthUser int             `json:"authuser"`
		Cookie   json.RawMessage `json:"cookie"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		writeJSON(w, 400, map[string]string{"error": "bad json"})
		return
	}
	cookie := strings.TrimSpace(string(p.Cookie))
	var s string
	if json.Unmarshal(p.Cookie, &s) == nil {
		cookie = s
	}
	if cookie == "" || cookie == "null" {
		writeJSON(w, 400, map[string]string{"error": "cookie 不能为空"})
		return
	}
	res, err := accountSyncContext(r.Context(), p.Label, p.AuthUser, cookie)
	if err != nil {
		writeJSON(w, 400, map[string]interface{}{"success": false, "error": err.Error()})
		return
	}
	msg := map[string]string{
		"added":     "已新建账号 #%d",
		"updated":   "已更新账号 #%d",
		"unchanged": "账号 #%d 的 cookie 没有变化",
	}[res.Action]
	if res.Action != "unchanged" {
		logf("[cookies] 扩展同步：账号 #%d %s label=%q authuser=%d", res.ID, res.Action, strings.TrimSpace(p.Label), p.AuthUser)
	}
	writeJSON(w, 200, map[string]interface{}{
		"success": true, "id": res.ID, "action": res.Action,
		"message": fmt.Sprintf(msg, res.ID),
	})
}
