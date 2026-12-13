package connections

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
)

// MaxConnections caps the number of socket entries transmitted per snapshot so
// busy hosts cannot blow up WebSocket frames or browser rendering.
const MaxConnections = 500

var tcpStateNames = map[string]string{
	"01": "ESTABLISHED",
	"02": "SYN_SENT",
	"03": "SYN_RECV",
	"04": "FIN_WAIT1",
	"05": "FIN_WAIT2",
	"06": "TIME_WAIT",
	"07": "CLOSE",
	"08": "CLOSE_WAIT",
	"09": "LAST_ACK",
	"0A": "LISTEN",
	"0B": "CLOSING",
	"0C": "NEW_SYN_RECV",
}

type procOwner struct {
	pid  int
	name string
}

// Collect reads live TCP and UDP sockets from /proc/net under procRoot
// (defaults to "/proc"). Missing or unreadable files are skipped gracefully.
func Collect(now time.Time, procRoot string) (contracts.NetworkConnectionsSnapshot, error) {
	if procRoot == "" {
		procRoot = "/proc"
	}
	owners := readSocketOwners(procRoot)
	var all []contracts.NetworkConnection
	var summary contracts.ConnectionSummary

	sources := []struct {
		protocol string
		file     string
		isIPv6   bool
	}{
		{protocol: "tcp", file: filepath.Join(procRoot, "net", "tcp"), isIPv6: false},
		{protocol: "tcp6", file: filepath.Join(procRoot, "net", "tcp6"), isIPv6: true},
		{protocol: "udp", file: filepath.Join(procRoot, "net", "udp"), isIPv6: false},
		{protocol: "udp6", file: filepath.Join(procRoot, "net", "udp6"), isIPv6: true},
	}

	readAny := false
	var firstErr error
	for _, src := range sources {
		data, err := os.ReadFile(src.file)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		readAny = true
		parsed := ParseProcNet(src.protocol, src.isIPv6, string(data), owners)
		all = append(all, parsed...)
	}
	if !readAny && firstErr != nil {
		return contracts.NetworkConnectionsSnapshot{}, firstErr
	}

	for _, c := range all {
		summary.Total++
		if strings.HasPrefix(c.Protocol, "udp") {
			summary.UDP++
		}
		switch c.State {
		case "ESTABLISHED":
			summary.Established++
		case "LISTEN":
			summary.Listening++
		case "TIME_WAIT":
			summary.TimeWait++
		case "CLOSE_WAIT":
			summary.CloseWait++
		case "SYN_SENT", "SYN_RECV", "NEW_SYN_RECV":
			summary.Syn++
		default:
			if !strings.HasPrefix(c.Protocol, "udp") {
				summary.Other++
			}
		}
	}

	// Prioritize LISTEN and ESTABLISHED entries so truncation preserves the
	// most actionable sockets first.
	sort.Slice(all, func(i, j int) bool {
		pi, pj := statePriority(all[i]), statePriority(all[j])
		if pi != pj {
			return pi < pj
		}
		if all[i].LocalPort != all[j].LocalPort {
			return all[i].LocalPort < all[j].LocalPort
		}
		if all[i].Protocol != all[j].Protocol {
			return all[i].Protocol < all[j].Protocol
		}
		if all[i].LocalAddr != all[j].LocalAddr {
			return all[i].LocalAddr < all[j].LocalAddr
		}
		return all[i].RemoteAddr < all[j].RemoteAddr
	})

	truncated := false
	if len(all) > MaxConnections {
		all = all[:MaxConnections]
		truncated = true
	}

	return contracts.NetworkConnectionsSnapshot{
		ObservedAt: now.UTC(),
		Truncated:  truncated,
		Summary:    summary,
		Items:      all,
	}, nil
}

func statePriority(c contracts.NetworkConnection) int {
	switch c.State {
	case "ESTABLISHED":
		return 0
	case "LISTEN":
		return 1
	case "SYN_SENT", "SYN_RECV", "NEW_SYN_RECV":
		return 2
	case "CLOSE_WAIT":
		return 3
	case "TIME_WAIT":
		return 4
	default:
		if strings.HasPrefix(c.Protocol, "udp") {
			return 5
		}
		return 6
	}
}

// ParseProcNet parses the contents of /proc/net/{tcp,tcp6,udp,udp6}.
func ParseProcNet(protocol string, isIPv6 bool, content string, owners map[string]procOwner) []contracts.NetworkConnection {
	var out []contracts.NetworkConnection
	isUDP := strings.HasPrefix(protocol, "udp")
	scanner := bufio.NewScanner(strings.NewReader(content))
	first := true
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if first {
			first = false
			if strings.HasPrefix(line, "sl") {
				continue
			}
		}
		fields := strings.Fields(line)
		if len(fields) < 10 {
			continue
		}
		localAddr, localPort, ok := parseEndpoint(fields[1], isIPv6)
		if !ok {
			continue
		}
		remoteAddr, remotePort, ok := parseEndpoint(fields[2], isIPv6)
		if !ok {
			continue
		}
		stateCode := strings.ToUpper(fields[3])
		state, known := tcpStateNames[stateCode]
		if !known {
			state = stateCode
		}
		// UDP listening sockets appear as 07 (CLOSE) in /proc/net/udp with
		// remote port 0; surface them cleanly as LISTEN for user clarity.
		if isUDP && stateCode == "07" && remotePort == 0 {
			state = "LISTEN"
		}
		conn := contracts.NetworkConnection{
			Protocol:   protocol,
			LocalAddr:  localAddr,
			LocalPort:  localPort,
			RemoteAddr: remoteAddr,
			RemotePort: remotePort,
			State:      state,
		}
		if owner, found := owners[fields[9]]; found {
			conn.PID = owner.pid
			conn.Process = owner.name
		}
		out = append(out, conn)
	}
	return out
}

func parseEndpoint(raw string, isIPv6 bool) (string, uint16, bool) {
	ipHex, portHex, found := strings.Cut(raw, ":")
	if !found {
		return "", 0, false
	}
	port64, err := strconv.ParseUint(portHex, 16, 16)
	if err != nil {
		return "", 0, false
	}
	var ip string
	if isIPv6 {
		ip, err = parseIPv6Hex(ipHex)
	} else {
		ip, err = parseIPv4Hex(ipHex)
	}
	if err != nil {
		return "", 0, false
	}
	return ip, uint16(port64), true
}

func parseIPv4Hex(h string) (string, error) {
	if len(h) != 8 {
		return "", fmt.Errorf("invalid ipv4 hex length: %d", len(h))
	}
	b, err := hex.DecodeString(h)
	if err != nil {
		return "", err
	}
	// /proc/net/tcp stores IPv4 addresses in host (little-endian) byte order on
	// little-endian Linux systems.
	addr := netip.AddrFrom4([4]byte{b[3], b[2], b[1], b[0]})
	return addr.String(), nil
}

func parseIPv6Hex(h string) (string, error) {
	if len(h) != 32 {
		return "", fmt.Errorf("invalid ipv6 hex length: %d", len(h))
	}
	b, err := hex.DecodeString(h)
	if err != nil {
		return "", err
	}
	// Each 32-bit word is stored in little-endian byte order.
	var raw [16]byte
	for i := 0; i < 16; i += 4 {
		raw[i] = b[i+3]
		raw[i+1] = b[i+2]
		raw[i+2] = b[i+1]
		raw[i+3] = b[i]
	}
	addr := netip.AddrFrom16(raw).Unmap()
	return addr.String(), nil
}

func readSocketOwners(procRoot string) map[string]procOwner {
	owners := make(map[string]procOwner)
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return owners
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		fdDir := filepath.Join(procRoot, entry.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		var name string
		nameLoaded := false
		for _, fd := range fds {
			target, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil {
				continue
			}
			if !strings.HasPrefix(target, "socket:[") || !strings.HasSuffix(target, "]") {
				continue
			}
			inode := target[len("socket:[") : len(target)-1]
			if !nameLoaded {
				nameLoaded = true
				comm, err := os.ReadFile(filepath.Join(procRoot, entry.Name(), "comm"))
				if err == nil {
					name = strings.TrimSpace(string(comm))
				}
			}
			owners[inode] = procOwner{pid: pid, name: name}
		}
	}
	return owners
}
