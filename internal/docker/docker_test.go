package docker

import (
	"testing"

	"github.com/moby/moby/api/types/container"
)

func TestCalcStats(t *testing.T) {
	var s container.StatsResponse
	s.CPUStats.CPUUsage.TotalUsage = 3_000
	s.PreCPUStats.CPUUsage.TotalUsage = 1_000
	s.CPUStats.SystemUsage = 20_000
	s.PreCPUStats.SystemUsage = 10_000
	s.CPUStats.OnlineCPUs = 4
	s.MemoryStats.Usage = 500
	s.MemoryStats.Limit = 1000
	s.MemoryStats.Stats = map[string]uint64{"inactive_file": 100}
	got := CalcStats("abc", s)
	if got.CPU != 80 || got.MemUsed != 400 || got.MemLimit != 1000 {
		t.Fatalf("got %+v", got)
	}
	if z := CalcStats("abc", container.StatsResponse{}); z.CPU != 0 {
		t.Fatalf("empty sample: %+v", z)
	}
}

func TestValidRef(t *testing.T) {
	for in, want := range map[string]bool{"abc123def456": true, "my-app_1.web": true, "../x": false, "a/b": false, "": false, "-x": false} {
		if ValidRef(in) != want {
			t.Errorf("%q: want %v", in, want)
		}
	}
}
