package server

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"strconv"
	"strings"
)

// readCPU reads /proc/stat: the "cpu" line first, then "cpu0", "cpu1", …
func readCPU() ([]cpuTimes, error) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return nil, err
	}
	var out []cpuTimes
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 5 || !strings.HasPrefix(f[0], "cpu") {
			continue
		}
		// user nice system idle iowait irq softirq steal (guest is part of user)
		var v [8]uint64
		for i := 0; i < 8 && i+1 < len(f); i++ {
			v[i], _ = strconv.ParseUint(f[i+1], 10, 64)
		}
		var total uint64
		for _, x := range v {
			total += x
		}
		idle := v[3] + v[4]
		out = append(out, cpuTimes{busy: total - idle, total: total})
	}
	if len(out) == 0 {
		return nil, errors.New("no cpu lines")
	}
	return out, nil
}

// readMem reads /proc/meminfo; "used" is what `free` and bottom call used:
// total minus available (page cache does not count).
func readMem() (memInfo, error) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return memInfo{}, err
	}
	kv := map[string]uint64{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		f := strings.Fields(v)
		if len(f) == 0 {
			continue
		}
		n, _ := strconv.ParseUint(f[0], 10, 64)
		kv[k] = n * 1024
	}
	total, ok := kv["MemTotal"]
	if !ok || total == 0 {
		return memInfo{}, errors.New("no MemTotal")
	}
	avail, ok := kv["MemAvailable"]
	if !ok { // very old kernels
		avail = kv["MemFree"] + kv["Buffers"] + kv["Cached"]
	}
	m := memInfo{total: total, used: total - min(avail, total), swapTotal: kv["SwapTotal"]}
	m.swapUsed = m.swapTotal - min(kv["SwapFree"], m.swapTotal)
	return m, nil
}

// readNet sums /proc/net/dev over all interfaces except loopback.
func readNet() (netCounters, error) {
	b, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return netCounters{}, err
	}
	var n netCounters
	for _, line := range strings.Split(string(b), "\n") {
		name, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if strings.TrimSpace(name) == "lo" {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 9 {
			continue
		}
		rx, _ := strconv.ParseUint(f[0], 10, 64)
		tx, _ := strconv.ParseUint(f[8], 10, 64)
		n.rx += rx
		n.tx += tx
	}
	return n, nil
}

// readLoad returns the 1, 5 and 15 minute load averages.
func readLoad() ([]float64, error) {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return nil, err
	}
	f := strings.Fields(string(b))
	if len(f) < 3 {
		return nil, errors.New("short loadavg")
	}
	out := make([]float64, 3)
	for i := range out {
		out[i], _ = strconv.ParseFloat(f[i], 64)
	}
	return out, nil
}

// readUptime returns the system's uptime in seconds.
func readUptime() (int64, error) {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0, err
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0, errors.New("empty uptime")
	}
	v, err := strconv.ParseFloat(f[0], 64)
	return int64(v), err
}

// procRSS returns the resident memory of this process (VmRSS), or the Go
// runtime's view when /proc is not readable.
func procRSS(fallback uint64) uint64 {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return fallback
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			f := strings.Fields(v)
			if len(f) > 0 {
				if n, err := strconv.ParseUint(f[0], 10, 64); err == nil {
					return n * 1024
				}
			}
		}
	}
	return fallback
}
