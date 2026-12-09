package monitoring

import (
	"testing"

	"github.com/Real-kia/payesh/internal/version"
)

func TestCoreDriftFlagsServersBehindHub(t *testing.T) {
	previous := version.Value
	t.Cleanup(func() { version.Value = previous })
	version.Value = "0.9.29"
	for _, tc := range []struct {
		server string
		behind bool
	}{{"0.9.26", true}, {"0.9.29", false}, {"0.9.29-dev.abc", false}, {"0.10.0", false}, {"", false}, {"dev", false}} {
		hub, behind := coreDrift(tc.server)
		if hub != "0.9.29" || behind != tc.behind {
			t.Fatalf("%q: got hub %q behind %v", tc.server, hub, behind)
		}
	}
	version.Value = "dev"
	if hub, behind := coreDrift("0.9.26"); hub != "" || behind {
		t.Fatalf("a development hub must not report drift: %q %v", hub, behind)
	}
}
