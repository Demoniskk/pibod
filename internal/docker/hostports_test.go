package docker

import (
	"slices"
	"testing"
)

func TestListenPorts(t *testing.T) {
	tcp := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:1E01 00000000:0000 0A 00000000:00000000 00:00000000 00000000   985        0 1001 1 0000000000000000 100 0 0 10 0
   1: 0100007F:2694 00000000:0000 0A 00000000:00000000 00:00000000 00000000   985        0 1002 1 0000000000000000 100 0 0 10 0
   2: 00000000:DCC1 00000000:0000 0A 00000000:00000000 00:00000000 00000000   985        0 9999 1 0000000000000000 100 0 0 10 0
   3: 3200A8C0:1E01 2100A8C0:C350 01 00000000:00000000 00:00000000 00000000   985        0 1001 1 0000000000000000 100 0 0 10 0
`
	tcp6 := `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000000000000:DC31 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000   985        0 1003 1 0000000000000000 100 0 0 10 0
   1: 00000000000000000000000001000000:2224 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000   985        0 1004 1 0000000000000000 100 0 0 10 0
`
	mine := map[string]bool{"1001": true, "1002": true, "1003": true, "1004": true}
	got := append(listenPorts(tcp, mine), listenPorts(tcp6, mine)...)
	// 7681 listening; 9876 on 127.0.0.1 and 8740 on ::1 skipped; 56513 belongs to another process;
	// the established row (st 01) is not a listener.
	if want := []int{7681, 56369}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestHostPortsRejectsBadID(t *testing.T) {
	for _, id := range []string{"", "abc", "../../etc", "ABCDEF123456"} {
		if _, err := HostPorts(id); err == nil {
			t.Errorf("accepted %q", id)
		}
	}
}
