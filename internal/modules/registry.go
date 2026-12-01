package modules

import (
	"encoding/base64"
	"errors"
	"os"
	"strings"

	"github.com/Real-kia/payesh/internal/trust"
)

// The release builder injects only the public verification key.
var ReleaseSigningKeyID, ReleaseSigningPublicKey string

func TrustRegistryFromEnvironment() (*trust.Registry, error) {
	anchors := []trust.Anchor{ProcessTrustAnchor()}
	for _, pair := range [][2]string{
		{ReleaseSigningKeyID, ReleaseSigningPublicKey},
		{strings.TrimSpace(os.Getenv("PAYESH_MODULE_TRUST_KEY_ID")), strings.TrimSpace(os.Getenv("PAYESH_MODULE_TRUST_PUBLIC_KEY_B64"))},
	} {
		id, encoded := pair[0], pair[1]
		if id == "" && encoded == "" {
			continue
		}
		key, err := base64.RawURLEncoding.DecodeString(encoded)
		if err != nil || id == "" || len(key) != 32 {
			return nil, errors.New("invalid Ed25519 module trust anchor")
		}
		for _, anchor := range anchors {
			if anchor.KeyID == id && string(anchor.PublicKey) != string(key) {
				return nil, errors.New("conflicting module trust anchors for " + id)
			}
		}
		anchors = append(anchors, trust.Anchor{KeyID: id, PublicKey: key})
	}
	return trust.NewRegistry(anchors...)
}
