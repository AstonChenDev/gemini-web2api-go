package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestTransientProxyFailuresCountRequestsAndRecover(t *testing.T) {
	resetSeedState(t)
	id, err := proxyCreate("test", "http://127.0.0.1:1", 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		slotsMu.Lock()
		delete(slots, id)
		slotsMu.Unlock()
	})
	for i := 1; i <= proxyFailThreshold; i++ {
		a := proxyAttempts{proxy: listProxies()[0]}
		a.failed(200, nil, errors.New("empty"))
		a.failed(0, context.DeadlineExceeded, context.DeadlineExceeded)
		a.failed(200, nil, errors.New("empty"))
		if got := listProxies()[0].FailCount; got != i-1 {
			t.Fatalf("retry changed streak to %d", got)
		}
		a.finishFailure()
		loadProxies() // 每分钟定时刷新
		p := listProxies()[0]
		if p.FailCount != i || proxyUsable(p, p.LastUsed, 120) != (i < proxyFailThreshold) {
			t.Fatalf("after request %d: %+v", i, p)
		}
	}

	p := listProxies()[0]
	if p.retryAt(120) != p.LastUsed+300 || proxyUsable(p, p.LastUsed+299, 120) || !proxyUsable(p, p.LastUsed+300, 120) {
		t.Fatalf("first recovery time: %+v", p)
	}
	if p.retryAt(2) != p.LastUsed+120 || proxyUsable(p, p.LastUsed+86400, 0) {
		t.Fatal("must respect shorter configured cooldown and manual reset")
	}
	// 同一批已经发出的失败不能把第一次等待翻倍。
	recordProxyResult(Proxy{ID: id, URL: p.URL}, errors.New("late empty"), true)
	if p = listProxies()[0]; p.transientDelayMin != 5 {
		t.Fatalf("late request extended backoff: %+v", p)
	}
	for _, mins := range []int64{10, 20, 40, 80, 120, 120} {
		a := proxyAttempts{proxy: p}
		if a.limit() != 1 {
			t.Fatal("half-open requests must have only one attempt")
		}
		a.failed(200, nil, errors.New("empty"))
		a.finishFailure()
		p = listProxies()[0]
		if p.retryAt(120)-p.LastUsed != mins*60 {
			t.Fatalf("want %d minutes, got %+v", mins, p)
		}
	}
	recordProxyResult(p, nil, false)
	loadProxies()
	p = listProxies()[0]
	if p.FailCount != 0 || p.LastError != "" || p.retryAt(120) != 0 || p.transientDelayMin != 0 {
		t.Fatalf("did not recover: %+v", p)
	}
}

func TestProxyHardErrorsRetainFullCooldown(t *testing.T) {
	resetSeedState(t)
	id, err := proxyCreate("test", "http://127.0.0.1:1", 1)
	if err != nil {
		t.Fatal(err)
	}
	p := listProxies()[0]
	a := proxyAttempts{proxy: p}
	a.failed(200, errUpstreamFailureReply, errUpstreamFailureReply)
	a.failed(200, errIdleTimeout, errIdleTimeout)
	a.finishFailure()
	if listProxies()[0].FailCount != 0 {
		t.Fatal("application failures should not count")
	}
	a.failed(200, nil, errors.New("empty"))
	a.failed(429, context.DeadlineExceeded, errors.New("rate limited"))
	a.failed(200, nil, errors.New("empty"))
	a.finishFailure()
	p = listProxies()[0]
	if p.FailCount != 1 || p.LastError != "rate limited" {
		t.Fatalf("hard error lost: %+v", p)
	}
	for i := 1; i < proxyFailThreshold; i++ {
		recordProxyResult(p, errors.New("empty"), true)
	}
	p = listProxies()[0]
	if p.retryAt(120) != p.LastUsed+7200 {
		t.Fatal("mixed streak should keep full cooldown")
	}
	if err := proxyResetFailures(id); err != nil || listProxies()[0].FailCount != 0 {
		t.Fatalf("reset failed: %v", err)
	}
	legacy := Proxy{ID: id, Enabled: true, LastUsed: 100, FailCount: 6, LastError: "upstream returned no content frame (raw 48 bytes)"}
	if proxyUsable(legacy, 500, 120) {
		t.Fatal("unknown historical failure streak shortened")
	}
}

func TestHalfOpenProxyOnlyAdmitsOneAcrossRoutes(t *testing.T) {
	const id = 99901111
	p := Proxy{ID: id, Enabled: true, FailCount: 5, LastUsed: time.Now().Unix() - 310, transientDelayMin: 5}
	withTestProxySlot(t, p, func(c *RuntimeConfig) {
		c.PerIPConcurrent = 0
		c.StrictProxyBinding = true
	})
	var wg sync.WaitGroup
	won := make(chan int64, 32)
	for i := range cap(won) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// 一半从严格绑定走，另一半走普通轮询。
			got, ok, _ := acquireSlot(int64(i%2) * id)
			if ok {
				won <- got.ID
			}
		}()
	}
	wg.Wait()
	if len(won) != 1 || <-won != id {
		t.Fatal("expected exactly one half-open slot")
	}
	if got := slotUsage(p, rtCfg(), time.Now().Unix()); got.State != "probing" || got.RPH != 1 {
		t.Fatalf("bad trial accounting: %+v", got)
	}
	releaseSlot(id)
	setProxyField(id, func(p *Proxy) { p.updateHealth(time.Now().Unix(), nil, false, false) })
	for range 2 {
		if _, ok, err := acquireSlot(id); !ok {
			t.Fatalf("successful probe didn't restore concurrency: %v", err)
		}
		defer releaseSlot(id)
	}
}

func TestRecoveryRespectsRollingLimitsAndReportsAvailability(t *testing.T) {
	const id = 99901112
	now := time.Now().Unix()
	p := Proxy{ID: id, Enabled: true, FailCount: 5, LastUsed: now - 310, transientDelayMin: 5}
	withTestProxySlot(t, p, func(c *RuntimeConfig) {
		c.PerIPRPH = 2
		c.StrictProxyBinding = true
	})
	s := getSlot(id)
	s.mu.Lock()
	s.hourWin = []int64{now - 3000, now - 2800, now - 30}
	s.mu.Unlock()
	if _, ok, err := acquireSlot(id); ok || err == nil {
		t.Fatal("rate-limited probe admitted")
	}
	w := httptest.NewRecorder()
	handleAdminUsage(w, httptest.NewRequest("GET", "/admin/api/usage", nil))
	var data struct {
		Items []SlotUsage `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, u := range data.Items {
		if u.ProxyID != id {
			continue
		}
		found = true
		if u.State != "rph" || u.RetryAt != now+801 || u.Inflight != 0 || u.RPH != 3 {
			t.Fatalf("bad capacity report: %+v", u)
		}
	}
	if !found {
		t.Fatal("missing proxy")
	}
	if u := slotUsage(p, rtCfg(), now+800); u.State != "rph" {
		t.Fatalf("early release: %+v", u)
	}
	if u := slotUsage(p, rtCfg(), now+801); u.State != "trial" {
		t.Fatalf("expected trial: %+v", u)
	}
	p.Enabled = false
	if u := slotUsage(p, rtCfg(), now+801); u.State != "disabled" {
		t.Fatalf("disabled proxy considered usable: %+v", u)
	}
}

func TestGenerationOnlyTouchesAdmittedAccounts(t *testing.T) {
	a, b := withTwoProxies(t, true)
	first := addTestAccount(t, "busy1")
	second := addTestAccount(t, "busy2")
	third := addTestAccount(t, "free")
	bindAccountProxy(first, a)
	bindAccountProxy(second, a)
	bindAccountProxy(third, b)
	mc := Models["gemini-4-hydrogen"]
	// 固定账号不能借用另一个账号的空闲出口。
	mc.PinAccountID = first
	if _, _, _, err := acquireGenerationSlot(mc, false, nil); err == nil {
		t.Fatal("pinned account moved to another route")
	}
	mc.PinAccountID = 0
	// 唯一可用的号被模型规则排除时，不能退成匿名。
	_, _, _, err := acquireGenerationSlot(mc, false, map[int64]bool{third: true})
	var busy *RateLimitError
	if !errors.As(err, &busy) || !busy.Bound {
		t.Fatalf("expected bound rate limit, got %v", err)
	}
	account, _, picked, err := acquireGenerationSlot(mc, false, nil)
	if err != nil || account == nil || account.ID != third || picked.ID != b {
		t.Fatalf("eligible route missed: %+v, %+v, %v", account, picked, err)
	}
	defer releaseSlot(picked.ID)
	if accountByID(first).LastUsedAt != 0 || accountByID(second).LastUsedAt != 0 || accountByID(third).LastUsedAt == 0 {
		t.Fatal("blocked accounts were marked as used")
	}
	// 上限到达后不能额外消耗名额或更新未出站账号。
	if _, _, _, err = acquireGenerationSlot(mc, false, nil); !errors.As(err, &busy) {
		t.Fatalf("expected exhaustion, got %v", err)
	}
	if u := slotUsage(picked, rtCfg(), time.Now().Unix()); u.Inflight != 1 || u.RPH != 1 {
		t.Fatalf("unexpected slot consumption: %+v", u)
	}
}

func TestProxyAvailabilityStates(t *testing.T) {
	const id = 99901113
	now := time.Now().Unix()
	p := Proxy{ID: id, Enabled: true, FailCount: 5, LastUsed: now}
	withTestProxySlot(t, p, nil)
	cfg := rtCfg()
	s := getSlot(id)
	s.mu.Lock()
	s.hourWin = []int64{now - 10}
	s.minuteWin = []int64{now - 10}
	s.mu.Unlock()
	cfg.PerIPRPH = 1
	cfg.ProxyCooldownMin = 5
	if u := slotUsage(p, cfg, now); u.State != "cooling" || u.RetryAt != now+3591 {
		t.Fatalf("longer rolling limit lost: %+v", u)
	}
	cfg.ProxyCooldownMin = 0
	if u := slotUsage(p, cfg, now); u.State != "manual" || u.RetryAt != 0 {
		t.Fatalf("manual reset should have no release time: %+v", u)
	}
	p.FailCount = 0
	cfg.PerIPRPH = 0
	cfg.PerIPRPM = 1
	if u := slotUsage(p, cfg, now); u.State != "rpm" || u.RetryAt != now+51 {
		t.Fatalf("bad minute window: %+v", u)
	}
	if u := slotUsage(p, cfg, now+51); u.State != "ready" || u.RetryAt != 0 {
		t.Fatalf("ready route missed: %+v", u)
	}
}
