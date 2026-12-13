package contracts

import "time"

// ConnectionsCapability is advertised by agents that can report live TCP/UDP
// connections and listening sockets from /proc/net.
const ConnectionsCapability = "network-connections"

// NetworkConnection represents a single TCP or UDP socket entry on a node.
type NetworkConnection struct {
	Protocol   string `json:"protocol"` // tcp, tcp6, udp, udp6
	LocalAddr  string `json:"local_addr"`
	LocalPort  uint16 `json:"local_port"`
	RemoteAddr string `json:"remote_addr"`
	RemotePort uint16 `json:"remote_port"`
	State      string `json:"state"` // ESTABLISHED, LISTEN, TIME_WAIT, etc.
	PID        int    `json:"pid,omitempty"`
	Process    string `json:"process,omitempty"`
}

// ConnectionSummary provides aggregate counts across all observed sockets
// before snapshot truncation.
type ConnectionSummary struct {
	Total       int `json:"total"`
	Established int `json:"established"`
	Listening   int `json:"listening"`
	TimeWait    int `json:"time_wait"`
	CloseWait   int `json:"close_wait"`
	Syn         int `json:"syn"`
	UDP         int `json:"udp"`
	Other       int `json:"other"`
}

// NetworkConnectionsSnapshot is a bounded point-in-time snapshot of a node's
// TCP/UDP connections and listening ports.
type NetworkConnectionsSnapshot struct {
	ObservedAt time.Time           `json:"observed_at"`
	Truncated  bool                `json:"truncated"`
	Summary    ConnectionSummary   `json:"summary"`
	Items      []NetworkConnection `json:"items"`
}
