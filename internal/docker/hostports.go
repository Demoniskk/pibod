package docker

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var reContainerID = regexp.MustCompile(`^[0-9a-f]{12,64}$`)

// HostPorts lists the TCP ports that a host-network container's processes listen on
// (loopback-only sockets excluded). Docker has no port mappings for such containers, so
// this reads /proc: it needs root and runs in the helper (`pibod helper container-ports <id>`).
func HostPorts(id string) ([]int, error) {
	if !reContainerID.MatchString(id) {
		return nil, errors.New("invalid container id")
	}
	inodes := map[string]bool{}
	cgroups, _ := filepath.Glob("/proc/[0-9]*/cgroup")
	for _, cg := range cgroups {
		b, err := os.ReadFile(cg)
		if err != nil || !strings.Contains(string(b), id) { // cgroup path holds the container id
			continue
		}
		fds, _ := os.ReadDir(filepath.Join(filepath.Dir(cg), "fd"))
		for _, fd := range fds {
			l, err := os.Readlink(filepath.Join(filepath.Dir(cg), "fd", fd.Name()))
			if err == nil && strings.HasPrefix(l, "socket:[") {
				inodes[strings.TrimSuffix(strings.TrimPrefix(l, "socket:["), "]")] = true
			}
		}
	}
	var ports []int
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		if b, err := os.ReadFile(f); err == nil {
			ports = append(ports, listenPorts(string(b), inodes)...)
		}
	}
	slices.Sort(ports)
	return slices.Compact(ports), nil
}

// listenPorts parses a /proc/net/tcp{,6} table: ports in LISTEN state owned by one of inodes,
// skipping sockets bound to loopback (not reachable from the LAN).
func listenPorts(table string, inodes map[string]bool) []int {
	var out []int
	sc := bufio.NewScanner(strings.NewReader(table))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 10 || f[3] != "0A" || !inodes[f[9]] {
			continue
		}
		addr, port, ok := strings.Cut(f[1], ":")
		if !ok || isLoopback(addr) {
			continue
		}
		if p, err := strconv.ParseUint(port, 16, 16); err == nil {
			out = append(out, int(p))
		}
	}
	return out
}

// isLoopback reads the kernel's hex address: IPv4 is little-endian (127.x ends in "7F").
func isLoopback(hex string) bool {
	switch len(hex) {
	case 8:
		return strings.HasSuffix(hex, "7F")
	case 32:
		return hex == "00000000000000000000000001000000" || // ::1
			(strings.HasPrefix(hex, "0000000000000000FFFF0000") && strings.HasSuffix(hex, "7F")) // ::ffff:127.x
	}
	return false
}
