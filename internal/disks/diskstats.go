package disks

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"time"
)

// IORate is bytes per second for one block device.
type IORate struct {
	Name     string  `json:"name"`
	ReadBps  float64 `json:"read_bps"`
	WriteBps float64 `json:"write_bps"`
}

// ParseDiskstats returns sectors read/written per device from /proc/diskstats (sectors are 512 bytes).
func ParseDiskstats(s string) map[string][2]uint64 {
	m := map[string][2]uint64{}
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 10 {
			continue
		}
		r, err1 := strconv.ParseUint(f[5], 10, 64)
		w, err2 := strconv.ParseUint(f[9], 10, 64)
		if err1 == nil && err2 == nil {
			m[f[2]] = [2]uint64{r, w}
		}
	}
	return m
}

// IOSampler turns diskstats counters into rates. One per SSE client.
type IOSampler struct {
	prev     map[string][2]uint64
	prevTime time.Time
}

// Sample returns rates for the given device names (zero on the first call).
func (s *IOSampler) Sample(names []string) []IORate {
	b, err := os.ReadFile("/proc/diskstats")
	if err != nil {
		return nil
	}
	now, cur := time.Now(), ParseDiskstats(string(b))
	dt := now.Sub(s.prevTime).Seconds()
	out := make([]IORate, 0, len(names))
	for _, n := range names {
		r := IORate{Name: n}
		c, p := cur[n], s.prev[n]
		if s.prev != nil && dt > 0 && c[0] >= p[0] && c[1] >= p[1] {
			r.ReadBps, r.WriteBps = float64(c[0]-p[0])*512/dt, float64(c[1]-p[1])*512/dt
		}
		out = append(out, r)
	}
	s.prev, s.prevTime = cur, now
	return out
}
