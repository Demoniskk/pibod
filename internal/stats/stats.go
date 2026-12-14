// Package stats reads CPU, memory, temperature, throttling and network figures from /proc and /sys.
package stats

import (
	"bufio"
	"context"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Snapshot is what the UI receives every tick.
type Snapshot struct {
	Time      time.Time  `json:"time"`
	CPU       float64    `json:"cpu"`   // total busy %, 0–100
	Cores     []float64  `json:"cores"` // per-core busy %
	Load      [3]float64 `json:"load"`
	UptimeSec float64    `json:"uptime_sec"`
	MemTotal  uint64     `json:"mem_total"` // bytes
	MemUsed   uint64     `json:"mem_used"`
	SwapTotal uint64     `json:"swap_total"`
	SwapUsed  uint64     `json:"swap_used"`
	TempC     *float64   `json:"temp_c"`    // nil when unavailable
	Throttled *Throttled `json:"throttled"` // nil when vcgencmd is unavailable
	Net       []NetRate  `json:"net"`
}

type NetRate struct {
	Iface   string  `json:"iface"`
	RxBps   float64 `json:"rx_bps"` // bytes per second
	TxBps   float64 `json:"tx_bps"`
	RxTotal uint64  `json:"rx_total"`
	TxTotal uint64  `json:"tx_total"`
}

// Sampler keeps the previous raw counters so it can turn them into rates. One per SSE client.
type Sampler struct {
	prevCPU  [][2]uint64 // per line of /proc/stat: busy, total
	prevNet  map[string][2]uint64
	prevTime time.Time
}

// Sample reads everything once. Rates are zero on the first call.
func (s *Sampler) Sample(ctx context.Context) Snapshot {
	now := time.Now()
	snap := Snapshot{Time: now}

	if b, err := os.ReadFile("/proc/stat"); err == nil {
		cur := ParseCPU(string(b))
		if len(s.prevCPU) == len(cur) && len(cur) > 0 {
			pct := make([]float64, len(cur))
			for i := range cur {
				pct[i] = busyPct(s.prevCPU[i], cur[i])
			}
			snap.CPU, snap.Cores = pct[0], pct[1:]
		}
		s.prevCPU = cur
	}
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		f := strings.Fields(string(b))
		for i := 0; i < 3 && i < len(f); i++ {
			snap.Load[i], _ = strconv.ParseFloat(f[i], 64)
		}
	}
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			snap.UptimeSec, _ = strconv.ParseFloat(f[0], 64)
		}
	}
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		m := ParseMeminfo(string(b))
		snap.MemTotal, snap.MemUsed = m["MemTotal"], m["MemTotal"]-m["MemAvailable"]
		snap.SwapTotal, snap.SwapUsed = m["SwapTotal"], m["SwapTotal"]-m["SwapFree"]
	}
	if b, err := os.ReadFile("/sys/class/thermal/thermal_zone0/temp"); err == nil {
		if milli, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64); err == nil {
			t := milli / 1000
			snap.TempC = &t
		}
	}
	tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	// pibod is in the video group, so vcgencmd needs no sudo.
	if out, err := exec.CommandContext(tctx, "vcgencmd", "get_throttled").Output(); err == nil {
		if t, err := ParseThrottled(string(out)); err == nil {
			snap.Throttled = &t
		}
	}
	if b, err := os.ReadFile("/proc/net/dev"); err == nil {
		cur := ParseNetDev(string(b))
		dt := now.Sub(s.prevTime).Seconds()
		for _, iface := range slices.Sorted(maps.Keys(cur)) {
			c := cur[iface]
			r := NetRate{Iface: iface, RxTotal: c[0], TxTotal: c[1]}
			if p, ok := s.prevNet[iface]; ok && dt > 0 && c[0] >= p[0] && c[1] >= p[1] {
				r.RxBps, r.TxBps = float64(c[0]-p[0])/dt, float64(c[1]-p[1])/dt
			}
			snap.Net = append(snap.Net, r)
		}
		s.prevNet = cur
	}
	s.prevTime = now
	return snap
}

func busyPct(prev, cur [2]uint64) float64 {
	if cur[1] <= prev[1] || cur[0] < prev[0] {
		return 0
	}
	return 100 * float64(cur[0]-prev[0]) / float64(cur[1]-prev[1])
}

// ParseCPU returns busy/total jiffies for the "cpu" line followed by each "cpuN" line.
func ParseCPU(s string) [][2]uint64 {
	var out [][2]uint64
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 5 || !strings.HasPrefix(f[0], "cpu") {
			continue
		}
		var total, idle uint64
		for i, v := range f[1:] {
			if i >= 8 { // guest/guest_nice are already counted in user/nice
				break
			}
			n, _ := strconv.ParseUint(v, 10, 64)
			total += n
			if i == 3 || i == 4 { // idle, iowait
				idle += n
			}
		}
		out = append(out, [2]uint64{total - idle, total})
	}
	return out
}

// ParseMeminfo returns values in bytes keyed by field name.
func ParseMeminfo(s string) map[string]uint64 {
	m := map[string]uint64{}
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		f := strings.Fields(v)
		if len(f) == 0 {
			continue
		}
		n, err := strconv.ParseUint(f[0], 10, 64)
		if err != nil {
			continue
		}
		if len(f) > 1 && f[1] == "kB" {
			n *= 1024
		}
		m[k] = n
	}
	return m
}

// ParseNetDev returns rx/tx byte counters per interface, skipping loopback and virtual veth pairs.
func ParseNetDev(s string) map[string][2]uint64 {
	m := map[string][2]uint64{}
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		f := strings.Fields(rest)
		if name == "lo" || strings.HasPrefix(name, "veth") || len(f) < 9 {
			continue
		}
		rx, err1 := strconv.ParseUint(f[0], 10, 64)
		tx, err2 := strconv.ParseUint(f[8], 10, 64)
		if err1 == nil && err2 == nil {
			m[name] = [2]uint64{rx, tx}
		}
	}
	return m
}
