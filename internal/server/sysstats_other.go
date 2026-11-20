//go:build !linux

package server

import "errors"

// Only Linux has readers so far; the overview shows "not available" for
// CPU, memory and network elsewhere (disk space works everywhere).

var errNoSysStats = errors.New("not available on this system")

func readCPU() ([]cpuTimes, error)   { return nil, errNoSysStats }
func readMem() (memInfo, error)      { return memInfo{}, errNoSysStats }
func readNet() (netCounters, error)  { return netCounters{}, errNoSysStats }
func readLoad() ([]float64, error)   { return nil, errNoSysStats }
func readUptime() (int64, error)     { return 0, errNoSysStats }
func procRSS(fallback uint64) uint64 { return fallback }
