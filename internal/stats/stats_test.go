package stats

import "testing"

func TestParseThrottled(t *testing.T) {
	tests := []struct {
		in      string
		want    Throttled
		wantErr bool
	}{
		{in: "throttled=0x0\n", want: Throttled{Raw: "0x0"}},
		{in: "throttled=0x50000", want: Throttled{Raw: "0x50000", UnderVoltageOccurred: true, ThrottledOccurred: true}},
		{in: "throttled=0x50005", want: Throttled{Raw: "0x50005", UnderVoltage: true, Throttled: true, UnderVoltageOccurred: true, ThrottledOccurred: true}},
		{in: "throttled=0xe000a", want: Throttled{Raw: "0xe000a", FreqCapped: true, SoftTempLimit: true, FreqCappedOccurred: true, ThrottledOccurred: true, SoftTempOccurred: true}},
		{in: "VCHI initialization failed", wantErr: true},
		{in: "throttled=0xzz", wantErr: true},
	}
	for _, tt := range tests {
		got, err := ParseThrottled(tt.in)
		if (err != nil) != tt.wantErr {
			t.Fatalf("%q: err = %v", tt.in, err)
		}
		if got != tt.want {
			t.Errorf("%q: got %+v, want %+v", tt.in, got, tt.want)
		}
	}
}

func TestParseCPU(t *testing.T) {
	got := ParseCPU("cpu  100 0 50 800 50 0 0 0 0 0\ncpu0 10 0 5 80 5 0 0 0 0 0\nintr 123\n")
	if len(got) != 2 || got[0] != [2]uint64{150, 1000} || got[1] != [2]uint64{15, 100} {
		t.Fatalf("got %v", got)
	}
	if p := busyPct([2]uint64{150, 1000}, [2]uint64{200, 1100}); p != 50 {
		t.Fatalf("busyPct = %v", p)
	}
}

func TestParseMeminfo(t *testing.T) {
	m := ParseMeminfo("MemTotal:        8000 kB\nMemAvailable:    6000 kB\nHugePages_Total:       0\n")
	if m["MemTotal"] != 8000*1024 || m["MemAvailable"] != 6000*1024 || m["HugePages_Total"] != 0 {
		t.Fatalf("got %v", m)
	}
}

func TestParseNetDev(t *testing.T) {
	in := `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo:    7832      43    0    0    0     0          0         0     7832      43    0    0    0     0       0          0
  eth0: 155614067  108419    0  944    0     0          0        21   684531    7323    0    4    0     0       0          0
docker0:       5       0    0    0    0     0          0         0        7       0    0   10    0     0       0          0
vethab12:      1       0    0    0    0     0          0         0        1       0    0    0    0     0       0          0
`
	m := ParseNetDev(in)
	if len(m) != 2 || m["eth0"] != [2]uint64{155614067, 684531} || m["docker0"] != [2]uint64{5, 7} {
		t.Fatalf("got %v", m)
	}
}
