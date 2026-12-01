package systemd

import "embed"

//go:embed payesh-bandwidth-module@.service payesh-bandwidth-watchdog@.service payesh-cpu-controls@.service payesh-ip-traffic@.service payesh-port-traffic@.service
var ModuleUnits embed.FS
