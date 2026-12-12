package app

import (
	"sort"
	"sync"
	"time"
)

// IPSlot 标识一个独立 IP（id=0 = 直连主机 IP；id>0 = 代理池里的代理）。
// 每个 slot 独立维护并发数 + 滑动窗口 RPM/RPH 计数。
//
// 限额来自 cfg.PerIP* 字段，默认基于实测 Google 单 IP 容忍度：
//   - 瞬时并发：5（实测 50 并发即时全过，但中长期会触发 sorry）
//   - 每分钟：30（留 2× 余量给突发）
//   - 每小时：80（实测区间 80-180 的下沿，见下）
//
// 单出口能打多少次没有单一数字，主要由**连接策略和出口质量**决定，判据只认
// 302 → /sorry/：并发 10 复用连接池 151/172/177，每次新建连接 106/109（两臂同时
// 起跑、同批出口、全程 80 秒，臂内极差只有 3 和 5）；静态 IP 上 188。
//
// 而**节奏比这些都关键**：10 次/分钟的平缓节奏连打 800 次、跨 110 分钟，一次没被拦。
// 被拦之后是硬拦，106-121 分钟自动恢复。
//
// 所以 hourWin 这个滚动 1 小时窗口是保守假设而不是实测结论——真正的阈值形态更接近
// "突发打满就拦、慢慢打不拦"，而不是"每小时 N 次"。默认取区间下沿，宁可少发。
// 明确按低速率跑的部署可以把 RPH 调高很多。

type ipSlot struct {
	mu        sync.Mutex
	inflight  int
	minuteWin []int64 // 滑动窗口里每个请求的 unix 时间戳（秒）
	hourWin   []int64
}

var (
	slotsMu sync.RWMutex
	slots   = map[int64]*ipSlot{} // proxy_id -> slot；0 = direct
)

func getSlot(proxyID int64) *ipSlot {
	slotsMu.RLock()
	s, ok := slots[proxyID]
	slotsMu.RUnlock()
	if ok {
		return s
	}
	slotsMu.Lock()
	defer slotsMu.Unlock()
	if s, ok := slots[proxyID]; ok {
		return s
	}
	s = &ipSlot{}
	slots[proxyID] = s
	return s
}

// trySlotAcquire 尝试占一个 slot；超额返回 false + 原因码。
// 调用方拿到 true 必须 deferred 调 slotRelease()。
//
//	"concurrent" — 已达瞬时并发上限
//	"rpm"        — 每分钟超限
//	"rph"        — 每小时超限
func trySlotAcquire(proxyID int64, trial bool) (bool, string) {
	s := getSlot(proxyID)
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().Unix()
	// 清掉过期窗口
	cutMin := now - 60
	cutHour := now - 3600
	s.minuteWin = pruneTimestamps(s.minuteWin, cutMin)
	s.hourWin = pruneTimestamps(s.hourWin, cutHour)

	if reason := s.blocked(rtCfg(), trial); reason != "" {
		return false, reason
	}

	s.inflight++
	s.minuteWin = append(s.minuteWin, now)
	s.hourWin = append(s.hourWin, now)
	return true, ""
}

// 调度和概览共用判断。调用方已持锁并清理过期记录。
func (s *ipSlot) blocked(cfg RuntimeConfig, trial bool) string {
	if (trial && s.inflight > 0) || (cfg.PerIPConcurrent > 0 && s.inflight >= cfg.PerIPConcurrent) {
		return "concurrent"
	}
	if cfg.PerIPRPM > 0 && len(s.minuteWin) >= cfg.PerIPRPM {
		return "rpm"
	}
	if cfg.PerIPRPH > 0 && len(s.hourWin) >= cfg.PerIPRPH {
		return "rph"
	}
	return ""
}

// slotRelease 释放并发计数（窗口计数自然过期，不在这里清）。
func slotRelease(proxyID int64) {
	s := getSlot(proxyID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight > 0 {
		s.inflight--
	}
}

// SlotUsage admin UI 看用量用。
type SlotUsage struct {
	ProxyID   int64  `json:"proxy_id"`
	Inflight  int    `json:"inflight"`
	RPM       int    `json:"rpm"`
	RPH       int    `json:"rph"`
	LimitConc int    `json:"limit_concurrent"`
	LimitRPM  int    `json:"limit_rpm"`
	LimitRPH  int    `json:"limit_rph"`
	State     string `json:"state"`
	RetryAt   int64  `json:"retry_at"`
}

// 时间戳恰好等于窗口起点时仍计入使用量，因此需要再等一秒。
// 调低配置后可能已超出多次，要等到足够多的旧记录退出窗口。
func windowReadyAt(win []int64, limit int, seconds int64) int64 {
	if limit <= 0 || len(win) < limit {
		return 0
	}
	return win[len(win)-limit] + seconds + 1
}

func slotUsage(p Proxy, cfg RuntimeConfig, now int64) SlotUsage {
	s := getSlot(p.ID)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.minuteWin = pruneTimestamps(s.minuteWin, now-60)
	s.hourWin = pruneTimestamps(s.hourWin, now-3600)
	u := SlotUsage{
		ProxyID: p.ID, Inflight: s.inflight, RPM: len(s.minuteWin), RPH: len(s.hourWin),
		LimitConc: cfg.PerIPConcurrent, LimitRPM: cfg.PerIPRPM, LimitRPH: cfg.PerIPRPH,
	}
	trial := p.FailCount >= proxyFailThreshold
	at := p.retryAt(cfg.ProxyCooldownMin)
	switch {
	case !p.Enabled:
		u.State = "disabled"
		return u
	case at < 0:
		u.State = "manual"
		return u
	case at > now:
		u.State, u.RetryAt = "cooling", at
	case trial && s.inflight > 0:
		u.State = "probing"
	default:
		u.State = s.blocked(cfg, trial)
		if u.State == "" {
			u.State = "ready"
			if trial {
				u.State = "trial"
			}
		}
	}
	u.RetryAt = max(u.RetryAt, windowReadyAt(s.minuteWin, cfg.PerIPRPM, 60),
		windowReadyAt(s.hourWin, cfg.PerIPRPH, 3600))
	return u
}

// 保留停用出口的历史用量，但不把它们或未启用的直连算作空闲容量。
func allSlotUsage() []SlotUsage {
	cfg := rtCfg()
	proxies := listProxies()
	byID := make(map[int64]Proxy, len(proxies))
	for _, p := range proxies {
		if p.Enabled {
			byID[p.ID] = p
		}
	}
	if len(proxies) == 0 || cfg.FallbackDirect {
		byID[0] = Proxy{Enabled: true}
	}
	slotsMu.RLock()
	for id := range slots {
		if _, ok := byID[id]; !ok && id != 0 {
			byID[id] = Proxy{ID: id}
		}
	}
	slotsMu.RUnlock()
	now := time.Now().Unix()
	out := make([]SlotUsage, 0, len(byID))
	for _, p := range byID {
		out = append(out, slotUsage(p, cfg, now))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ProxyID < out[j].ProxyID })
	return out
}

func pruneTimestamps(ts []int64, cutoff int64) []int64 {
	// ts 是按时间递增追加的，找第一个 >= cutoff 的位置切掉前面
	i := 0
	for i < len(ts) && ts[i] < cutoff {
		i++
	}
	if i == 0 {
		return ts
	}
	return ts[i:]
}
