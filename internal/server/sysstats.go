package server

import (
	"encoding/json"
	"net/http"
	"runtime"
	"strconv"
	"sync"
	"time"
)

// System monitor for the administration overview: CPU, memory and network
// sampled every two seconds, like `bottom` shows them. Sampling runs only
// while an administrator has the overview open (it starts with the first
// request and stops some minutes after the last one), so an idle server
// does no work for it. The readers are per platform (sysstats_linux.go);
// where one is missing the page shows "not available".

const (
	sysInterval = 2 * time.Second
	sysKeep     = 150             // samples: five minutes
	sysIdle     = 5 * time.Minute // stop sampling after the last request
)

// cpuTimes are cumulative jiffies of one CPU (or all, for the first entry).
type cpuTimes struct{ busy, total uint64 }

// memInfo in bytes.
type memInfo struct{ total, used, swapTotal, swapUsed uint64 }

// netCounters are cumulative bytes over all interfaces but loopback.
type netCounters struct{ rx, tx uint64 }

type sysSample struct {
	T     int64     `json:"t"`               // Unix milliseconds
	CPU   *float64  `json:"cpu,omitempty"`   // percent of all cores
	Cores []float64 `json:"cores,omitempty"` // percent per core
	Mem   *memJSON  `json:"mem,omitempty"`
	RX    *float64  `json:"rx,omitempty"` // bytes per second
	TX    *float64  `json:"tx,omitempty"`
}

type memJSON struct {
	Total     uint64 `json:"total"`
	Used      uint64 `json:"used"`
	SwapTotal uint64 `json:"swapTotal"`
	SwapUsed  uint64 `json:"swapUsed"`
}

type sysMonitor struct {
	mu      sync.Mutex
	samples []sysSample
	running bool
	lastReq time.Time

	prevCPU []cpuTimes
	prevNet *netCounters
	prevT   time.Time
	net     netCounters // latest totals
}

// touch notes a request and starts sampling if needed.
func (m *sysMonitor) touch() {
	m.mu.Lock()
	m.lastReq = time.Now()
	start := !m.running
	if start {
		m.running = true
		m.samples, m.prevCPU, m.prevNet = nil, nil, nil
		m.sample() // baseline, so the first real sample follows soon
	}
	m.mu.Unlock()
	if start {
		go m.loop()
	}
}

func (m *sysMonitor) loop() {
	t := time.NewTicker(sysInterval)
	defer t.Stop()
	for range t.C {
		m.mu.Lock()
		if time.Since(m.lastReq) > sysIdle {
			m.running = false
			m.samples = nil
			m.mu.Unlock()
			return
		}
		m.sample()
		m.mu.Unlock()
	}
}

// sample reads the counters and appends the rates since the previous read
// (m.mu held). The first call only sets the baseline.
func (m *sysMonitor) sample() {
	now := time.Now()
	cpus, cpuErr := readCPU()
	mem, memErr := readMem()
	nc, netErr := readNet()
	s := sysSample{T: now.UnixMilli()}
	have := false
	if cpuErr == nil && len(m.prevCPU) == len(cpus) && len(cpus) > 0 {
		pct := func(a, b cpuTimes) float64 {
			if b.total <= a.total {
				return 0
			}
			return round1(100 * float64(b.busy-min(b.busy, a.busy)) / float64(b.total-a.total))
		}
		all := pct(m.prevCPU[0], cpus[0])
		s.CPU = &all
		for i := 1; i < len(cpus); i++ {
			s.Cores = append(s.Cores, pct(m.prevCPU[i], cpus[i]))
		}
		have = true
	}
	if cpuErr == nil {
		m.prevCPU = cpus
	}
	if memErr == nil {
		s.Mem = &memJSON{mem.total, mem.used, mem.swapTotal, mem.swapUsed}
	}
	if netErr == nil {
		if m.prevNet != nil && !m.prevT.IsZero() {
			dt := now.Sub(m.prevT).Seconds()
			rate := func(a, b uint64) float64 {
				if b < a || dt <= 0 { // counter reset (interface gone)
					return 0
				}
				return float64(int64(float64(b-a) / dt))
			}
			rx, tx := rate(m.prevNet.rx, nc.rx), rate(m.prevNet.tx, nc.tx)
			s.RX, s.TX = &rx, &tx
			have = true
		}
		m.prevNet = &nc
		m.net = nc
	}
	m.prevT = now
	if !have {
		return
	}
	m.samples = append(m.samples, s)
	if len(m.samples) > sysKeep {
		m.samples = append(m.samples[:0], m.samples[len(m.samples)-sysKeep:]...)
	}
}

func round1(f float64) float64 { return float64(int64(f*10+0.5)) / 10 }

// adminStats answers the overview's polling: the samples newer than
// ?since= plus the current values that are not graphed.
func (s *Server) adminStats(w http.ResponseWriter, r *http.Request) {
	m := &s.sysmon
	m.touch()
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)

	m.mu.Lock()
	out := []sysSample{}
	for _, x := range m.samples {
		if x.T > since {
			out = append(out, x)
		}
	}
	netTotal := m.net
	m.mu.Unlock()

	free, total := diskSpace(s.cfg.DataDir)
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	resp := map[string]any{
		"interval":   sysInterval.Milliseconds(),
		"keep":       sysKeep,
		"samples":    out,
		"cores":      runtime.NumCPU(),
		"diskFree":   free,
		"diskTotal":  total,
		"rxTotal":    netTotal.rx,
		"txTotal":    netTotal.tx,
		"goroutines": runtime.NumGoroutine(),
		"procMem":    procRSS(ms.Sys),
	}
	if l, err := readLoad(); err == nil {
		resp["load"] = l
	}
	if up, err := readUptime(); err == nil {
		resp["uptime"] = up
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(resp)
}
