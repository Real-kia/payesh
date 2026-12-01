package main

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
	"github.com/Real-kia/payesh/internal/modules"
	"github.com/Real-kia/payesh/internal/trust"
)

type moduleAsset struct {
	name string
	data []byte
}

func ipTrafficManifests(release canonicalManifest, key ed25519.PrivateKey) ([]moduleAsset, error) {
	var assets []moduleAsset
	entry, _ := modules.Lookup("ip-traffic")
	createdAt, err := time.Parse(time.RFC3339, release.rawCreatedAt())
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, artifact := range release.Artifacts {
		if artifact.Name != entry.ID {
			continue
		}
		if artifact.OS != "linux" || (artifact.Arch != "amd64" && artifact.Arch != "arm64") || seen[artifact.Arch] {
			return nil, errors.New("invalid IP Traffic artifact platform")
		}
		seen[artifact.Arch] = true
		manifest := contracts.ModuleManifest{
			Format: contracts.ModuleManifestFormat, ModuleID: entry.ID, ModuleVersion: entry.LatestVersion,
			MinCore: release.Release, ProtocolMin: contracts.ProtocolVersion, ProtocolMax: contracts.ProtocolVersion,
			OS: artifact.OS, Architecture: artifact.Arch, CompressedBytes: artifact.CompressedBytes, UnpackedBytes: artifact.UnpackedBytes,
			SHA256: artifact.SHA256, RequiredPrivileges: entry.RequiredPrivileges, SigningKeyID: release.SigningKeyID, CreatedAt: createdAt,
		}
		if err := manifest.Validate(); err != nil {
			return nil, err
		}
		_, signature, err := trust.Sign(key, manifest)
		if err != nil {
			return nil, err
		}
		body, err := json.MarshalIndent(manifest, "", "  ")
		if err != nil {
			return nil, err
		}
		base := "ip-traffic-linux-" + artifact.Arch
		assets = append(assets, moduleAsset{base + ".manifest.json", append(body, '\n')}, moduleAsset{base + ".manifest.sig", []byte(signature + "\n")})
	}
	return assets, nil
}
