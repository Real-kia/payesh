package modules

import (
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
)

const (
	maxManifestAge    = 30 * 24 * time.Hour
	maxManifestFuture = 5 * time.Minute
)

var semverPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)
var plainReleasePattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
var protocolPattern = regexp.MustCompile(`^v([1-9][0-9]*)$`)

func validateManifestPolicy(manifest contracts.ModuleManifest, entry contracts.ModuleCatalogEntry, server contracts.Server, now time.Time) error {
	if manifest.ModuleVersion != entry.LatestVersion {
		return fmt.Errorf("modules: release %s is not the catalog-approved version %s", manifest.ModuleVersion, entry.LatestVersion)
	}
	if err := CheckCoreRange(manifest, server.Version); err != nil {
		return err
	}
	protocol, err := parseProtocol(contracts.ProtocolVersion)
	if err != nil {
		return err
	}
	protocolMin, err := parseProtocol(manifest.ProtocolMin)
	if err != nil {
		return fmt.Errorf("modules: protocol_min is invalid: %w", err)
	}
	protocolMax, err := parseProtocol(manifest.ProtocolMax)
	if err != nil {
		return fmt.Errorf("modules: protocol_max is invalid: %w", err)
	}
	if protocolMin > protocolMax || protocol < protocolMin || protocol > protocolMax {
		return errors.New("modules: core protocol is outside the manifest range")
	}
	if manifest.CreatedAt.After(now.Add(maxManifestFuture)) || (manifest.ModuleID != ProcessModuleID && manifest.ModuleID != "ip-traffic" && now.Sub(manifest.CreatedAt) > maxManifestAge) {
		return errors.New("modules: manifest is stale or dated too far in the future")
	}
	if manifest.SHA256 != strings.ToLower(manifest.SHA256) {
		return errors.New("modules: sha256 must be lowercase hexadecimal")
	}
	decoded, err := hex.DecodeString(manifest.SHA256)
	if err != nil || len(decoded) != 32 {
		return errors.New("modules: sha256 is invalid")
	}
	if missing := missingInventory(entry.Dependencies, manifest.Dependencies); missing != "" {
		return fmt.Errorf("modules: signed manifest omits catalog dependency %q", missing)
	}
	if missing := missingInventory(entry.RequiredPrivileges, manifest.RequiredPrivileges); missing != "" {
		return fmt.Errorf("modules: signed manifest omits catalog privilege %q", missing)
	}
	return nil
}

// Core compatibility error codes. Every API client sees the same codes and
// fields, so none of them has to parse a free-form lifecycle message.
const (
	CodeCoreTooOld = "core_too_old"
	CodeCoreTooNew = "core_too_new"
)

// CoreCompatibilityError reports that a module release cannot run on a
// server's core. RequiredCore is the release's min_core and MaxCore its
// optional max_core. LatestCompatibleModule/Release name the newest release
// the server can run, when one is known; empty means none was found.
type CoreCompatibilityError struct {
	Code                    string
	ModuleID                string
	ModuleVersion           string
	ModuleRelease           string
	NodeCore                string
	RequiredCore            string
	MaxCore                 string
	LatestCompatibleModule  string
	LatestCompatibleRelease string
}

func (e *CoreCompatibilityError) Error() string {
	if e.Code == CodeCoreTooNew {
		return fmt.Sprintf("modules: server core %s is newer than this module release supports (max_core %s)", e.NodeCore, e.MaxCore)
	}
	message := fmt.Sprintf("modules: server core %s is older than this module release requires (min_core %s)", e.NodeCore, e.RequiredCore)
	if e.LatestCompatibleModule != "" {
		message += "; newest compatible release is " + e.LatestCompatibleModule
		if e.LatestCompatibleRelease != "" {
			message += " from " + e.LatestCompatibleRelease
		}
	} else {
		message += "; update the server's core first"
	}
	return message
}

// Fields returns the stable machine-readable error fields.
func (e *CoreCompatibilityError) Fields() map[string]string {
	fields := map[string]string{"node_core": e.NodeCore, "required_core": e.RequiredCore, "latest_compatible_module": e.LatestCompatibleModule}
	for key, value := range map[string]string{"module_id": e.ModuleID, "module_version": e.ModuleVersion, "module_release": e.ModuleRelease, "max_core": e.MaxCore, "latest_compatible_release": e.LatestCompatibleRelease} {
		if value != "" {
			fields[key] = value
		}
	}
	return fields
}

// CoreCompatibilityFromFields rebuilds the error a node reported.
func CoreCompatibilityFromFields(code string, fields map[string]string) *CoreCompatibilityError {
	return &CoreCompatibilityError{Code: code, ModuleID: fields["module_id"], ModuleVersion: fields["module_version"], ModuleRelease: fields["module_release"], NodeCore: fields["node_core"], RequiredCore: fields["required_core"], MaxCore: fields["max_core"], LatestCompatibleModule: fields["latest_compatible_module"], LatestCompatibleRelease: fields["latest_compatible_release"]}
}

// CheckCoreRange compares a module manifest's min_core/max_core with a
// server's core version. Pre-release suffixes are ignored, so a development
// build of 0.9.29 counts as 0.9.29.
func CheckCoreRange(manifest contracts.ModuleManifest, core string) error {
	current, err := parseSemver(core)
	if err != nil {
		return fmt.Errorf("modules: server core version is invalid: %w", err)
	}
	minimum, err := parseSemver(manifest.MinCore)
	if err != nil {
		return fmt.Errorf("modules: min_core is invalid: %w", err)
	}
	incompatible := &CoreCompatibilityError{ModuleID: manifest.ModuleID, ModuleVersion: manifest.ModuleVersion, NodeCore: core, RequiredCore: manifest.MinCore, MaxCore: manifest.MaxCore}
	if compareVersion(current, minimum) < 0 {
		incompatible.Code = CodeCoreTooOld
		return incompatible
	}
	if manifest.MaxCore != "" {
		maximum, err := parseSemver(manifest.MaxCore)
		if err != nil {
			return fmt.Errorf("modules: max_core is invalid: %w", err)
		}
		if compareVersion(minimum, maximum) > 0 {
			return errors.New("modules: manifest min_core is above max_core")
		}
		if compareVersion(current, maximum) > 0 {
			incompatible.Code = CodeCoreTooNew
			return incompatible
		}
	}
	return nil
}

// CompareCoreVersions orders two semantic versions, ignoring pre-release
// suffixes. ok is false when either value is not a semantic version.
func CompareCoreVersions(a, b string) (int, bool) {
	left, err := parseSemver(a)
	if err != nil {
		return 0, false
	}
	right, err := parseSemver(b)
	if err != nil {
		return 0, false
	}
	return compareVersion(left, right), true
}

func missingInventory(required, supplied []string) string {
	have := make(map[string]struct{}, len(supplied))
	for _, item := range supplied {
		have[item] = struct{}{}
	}
	for _, item := range required {
		if _, ok := have[item]; !ok {
			return item
		}
	}
	return ""
}

func parseSemver(value string) ([3]uint64, error) {
	match := semverPattern.FindStringSubmatch(value)
	if match == nil {
		return [3]uint64{}, fmt.Errorf("%q is not semantic versioning", value)
	}
	var parsed [3]uint64
	for index := range parsed {
		n, err := strconv.ParseUint(match[index+1], 10, 64)
		if err != nil {
			return [3]uint64{}, err
		}
		parsed[index] = n
	}
	return parsed, nil
}

func compareVersion(a, b [3]uint64) int {
	for index := range a {
		if a[index] < b[index] {
			return -1
		}
		if a[index] > b[index] {
			return 1
		}
	}
	return 0
}

func parseProtocol(value string) (uint64, error) {
	match := protocolPattern.FindStringSubmatch(value)
	if match == nil {
		return 0, fmt.Errorf("protocol %q is invalid", value)
	}
	return strconv.ParseUint(match[1], 10, 64)
}
