package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 只信当前登录页的初始化对象。页面正文、历史会话、账号切换器都可能包含其他邮箱。
var wizAssignment = regexp.MustCompile(`(?:^|[;>\s])(?:window\.)?WIZ_global_data\s*=\s*\{\s*`)
var errWrongAccountIndex = errors.New("页面账号序号与所选账号不符，请检查 /u/N")
var errDifferentEmail = errors.New("登录邮箱与原账号不一致，已保留原凭证")
var errUnverifiedEmail = errors.New("暂时无法核对登录邮箱，已保留原凭证，请稍后重试")
var errAccountChanged = errors.New("账号已变更，请同步状态后重试")

func signedInEmail(body []byte, token string, authuser int) (string, error) {
	if token == "" {
		return "", nil
	}
	var email string
	for _, loc := range wizAssignment.FindAllIndex(body, -1) {
		var data struct {
			Token string          `json:"SNlM0e"`
			Email string          `json:"oPEP7c"`
			Index json.RawMessage `json:"QrtxK"`
		}
		start := loc[0] + bytes.IndexByte(body[loc[0]:loc[1]], '{')
		if err := json.NewDecoder(bytes.NewReader(body[start:])).Decode(&data); err != nil || data.Token != token {
			continue
		}
		if len(data.Index) == 0 || string(data.Index) == "null" {
			// 多账号若缺少序号，不能确认是否被回退到了默认登录态。
			if authuser != 0 {
				continue
			}
		} else {
			index := string(data.Index)
			if index != strconv.Itoa(authuser) && index != strconv.Quote(strconv.Itoa(authuser)) {
				return "", errWrongAccountIndex
			}
		}
		value := strings.TrimSpace(data.Email)
		addr, err := mail.ParseAddress(value)
		if err != nil || len(value) > 254 || addr.Name != "" || addr.Address != value || strings.ContainsAny(value, "\r\n\t ") {
			continue
		}
		if email != "" && !strings.EqualFold(email, value) {
			return "", errDifferentEmail
		}
		email = strings.ToLower(value)
	}
	return email, nil
}

// 测试替换页面读取函数即可覆盖检测、导入、换凭证，不需要真实账号。
var readAccountPage = fetchAppPageContext

// 复用检测的 /app 请求和调度规则，邮箱缺失不代表登录失败。
func inspectLogin(ctx context.Context, a CookieAccount) (email string, route Proxy, err error) {
	p, ok, err := acquireSlot(a.ProxyID)
	if !ok {
		return "", Proxy{}, fmt.Errorf("拿不到出口：%w", err)
	}
	defer releaseSlot(p.ID)
	if p.Name == "" {
		p.Name = "直连"
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	body, err := readAccountPage(ctx, a.Cookie, a.AuthUser, p.URL)
	if err != nil {
		return "", p, err
	}
	entry := parsePageTokens(body)
	if entry.token == "" {
		return "", p, errMissingXSRFToken
	}
	email, err = signedInEmail(body, entry.token, a.AuthUser)
	if err != nil {
		return "", p, err
	}
	if a.Email != "" && email != "" && !strings.EqualFold(a.Email, email) {
		return "", p, errDifferentEmail
	}
	if a.ID > 0 && a.Cookie != "" {
		xsrfMu.Lock()
		xsrfCache[xsrfKey(a.Cookie, a.AuthUser)] = entry
		xsrfMu.Unlock()
	}
	return email, p, nil
}

// 与账号池挑号锁分开。仅串行化本进程内的去重与写入，不在锁内访问上游。
var emailWriteMu sync.Mutex

type duplicateAccountError struct{ id int64 }

func (e *duplicateAccountError) Error() string {
	return fmt.Sprintf("该账号已存在（#%d），请在原账号中更新 Cookie", e.id)
}

func checkDuplicateEmail(email string, exclude int64) error {
	if email == "" {
		return nil
	}
	var id int64
	err := getDB().QueryRow(`SELECT id FROM accounts WHERE email=? AND id<>? ORDER BY id LIMIT 1`, email, exclude).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return errors.New("无法核对重复账号")
	}
	return &duplicateAccountError{id}
}

// 同一会话导入多次时，无需再从另一个出口发起识别。不同序号仍按不同账号处理。
func checkDuplicateSession(a CookieAccount) error {
	rows, err := getDB().Query(`SELECT id, cookie FROM accounts WHERE authuser=?`, a.AuthUser)
	if err != nil {
		return err
	}
	defer rows.Close()
	ident := cookieIdentity(a.Cookie)
	for rows.Next() {
		var id int64
		var c string
		if err := rows.Scan(&id, &c); err != nil {
			return err
		}
		if cookieIdentity(c) == ident {
			return &duplicateAccountError{id}
		}
	}
	return rows.Err()
}

// 新账号可以先保存为待识别，稍后补全。能识别的重复邮箱及同一浏览器会话的同一序号不重复写入。
func importAccount(ctx context.Context, a CookieAccount) (int64, error) {
	if err := checkDuplicateSession(a); err != nil {
		return 0, err
	}
	email, route, err := inspectLogin(ctx, a)
	if errors.Is(err, errWrongAccountIndex) || errors.Is(err, errDifferentEmail) {
		return 0, err
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	emailWriteMu.Lock()
	defer emailWriteMu.Unlock()
	if err := checkDuplicateEmail(email, 0); err != nil {
		return 0, err
	}
	if err := checkDuplicateSession(a); err != nil {
		return 0, err
	}
	// 新账号第一次成功登录时就固定严格绑定的出口，避免第一次生成再次分配。
	if err == nil && rtCfg().StrictProxyBinding {
		a.ProxyID = route.ID
	}
	return insertID(`INSERT INTO accounts(label,email,cookie,status,note,created_at,authuser,proxy_id) VALUES (?,?,?,?,?,?,?,?)`,
		strings.TrimSpace(a.Label), email, a.Cookie, "enabled", strings.TrimSpace(a.Note), time.Now().Unix(), a.AuthUser, a.ProxyID)
}

// 如果已有核实过的邮箱，更换凭证或账号序号必须与原账号匹配。
// 未识别的历史账号仍可换掉失效凭证，不能把用户随意填写的标签作为身份依据。
func verifyReplacement(ctx context.Context, old CookieAccount, cookie string, authuser int, proxyID int64) (string, error) {
	next := old
	next.Cookie, next.AuthUser, next.ProxyID = cookie, authuser, proxyID
	// 校验前不将候选凭证对应的 token 放进请求缓存。
	next.ID = 0
	email, _, err := inspectLogin(ctx, next)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if errors.Is(err, errWrongAccountIndex) || errors.Is(err, errDifferentEmail) {
		return "", err
	}
	if old.Email != "" && (err != nil || email == "") {
		return "", errUnverifiedEmail
	}
	return email, nil
}

// 后台补全与面板检测均不能覆盖另一次操作换入的账号。允许同会话的常规票据轮转。
func saveDetectedEmail(a CookieAccount, email string) error {
	emailWriteMu.Lock()
	defer emailWriteMu.Unlock()
	cur := accountByID(a.ID)
	if cur == nil || cur.AuthUser != a.AuthUser || cookieIdentity(cur.Cookie) != cookieIdentity(a.Cookie) {
		return errAccountChanged
	}
	if email == "" || email == cur.Email {
		return nil
	}
	if cur.Email != "" {
		return errDifferentEmail
	}
	// 存量重复记录保留并在面板提示，不自动合并或删除。
	res, err := getDB().Exec(`UPDATE accounts SET email=? WHERE id=? AND authuser=? AND cookie=? AND email=''`, email, a.ID, a.AuthUser, cur.Cookie)
	if err != nil {
		return errors.New("邮箱保存失败")
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errAccountChanged
	}
	return nil
}
