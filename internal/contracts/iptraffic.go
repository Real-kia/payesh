package contracts

import "time"

const IPTrafficCapability = "ip-traffic-observations"

// IPTrafficSnapshot is a complete sample of the node's current addresses.
type IPTrafficSnapshot struct {
	ObservedAt   time.Time              `json:"observed_at"`
	Observations []IPTrafficObservation `json:"observations"`
}

type IPTrafficAcknowledgement struct {
	ObservedAt time.Time `json:"observed_at"`
}

// IPTrafficObservation stores the latest per-IP byte/packet totals and rates.
type IPTrafficObservation struct {
	ServerID   ServerID  `json:"server_id"`
	IP         string    `json:"ip"`
	Family     string    `json:"family"`
	RxBytes    uint64    `json:"rx_bytes"`
	TxBytes    uint64    `json:"tx_bytes"`
	RxPackets  uint64    `json:"rx_packets"`
	TxPackets  uint64    `json:"tx_packets"`
	RxBps      float64   `json:"rx_bps"`
	TxBps      float64   `json:"tx_bps"`
	Generation string    `json:"generation"`
	ObservedAt time.Time `json:"observed_at"`
	Continuity string    `json:"continuity"`
	Reason     string    `json:"reason,omitempty"`
}
