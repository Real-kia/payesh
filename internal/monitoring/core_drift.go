package monitoring

import (
	"regexp"
	"strconv"

	"github.com/Real-kia/payesh/internal/version"
)

var coreVersionPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:[-+].*)?$`)

// coreDrift returns the hub's core version and whether serverVersion is
// older. Pre-release suffixes are ignored, so 0.9.29-dev.abc counts as
// 0.9.29. A development hub ("dev") reports no drift.
func coreDrift(serverVersion string) (string, bool) {
	hub := version.Value
	hubParts, ok := coreVersionParts(hub)
	if !ok {
		return "", false
	}
	serverParts, ok := coreVersionParts(serverVersion)
	if !ok {
		return hub, false
	}
	for index := range hubParts {
		if serverParts[index] != hubParts[index] {
			return hub, serverParts[index] < hubParts[index]
		}
	}
	return hub, false
}

func coreVersionParts(value string) ([3]uint64, bool) {
	match := coreVersionPattern.FindStringSubmatch(value)
	if match == nil {
		return [3]uint64{}, false
	}
	var parts [3]uint64
	for index := range parts {
		n, err := strconv.ParseUint(match[index+1], 10, 64)
		if err != nil {
			return [3]uint64{}, false
		}
		parts[index] = n
	}
	return parts, true
}
