package egress

import (
	"strings"
	"time"
)

// tls_profile.go defines stored TLS fingerprint parameters and validates
// profile names.
// A saved fingerprint supplies ordered TLS ClientHello parameters to the
// transport converter. Empty lists let the dialer choose its built-in values,
// while a nonempty extension list determines which parameter lists are
// advertised and in what extension order.

// TLSFingerprintProfile configures TLS ClientHello parameters
// used to reproduce a client's handshake fingerprint.
//
// CipherSuites, Curves, PointFormats, SignatureAlgorithms, ALPNProtocols,
// SupportedVersions, KeyShareGroups, PSKModes, and Extensions use transport
// defaults when empty. A nonempty Extensions list determines which
// corresponding parameters are advertised.
type TLSFingerprintProfile struct {
	ID                      int64     `json:"id"`
	Name                    string    `json:"name"`
	Description             *string   `json:"description"`
	EnableGREASE            bool      `json:"enable_grease"`
	CipherSuites            []uint16  `json:"cipher_suites"`
	Curves                  []uint16  `json:"curves"`
	PointFormats            []uint16  `json:"point_formats"`
	SignatureAlgorithms     []uint16  `json:"signature_algorithms"`
	SignatureAlgorithmsCert []uint16  `json:"signature_algorithms_cert"`
	ALPNProtocols           []string  `json:"alpn_protocols"`
	SupportedVersions       []uint16  `json:"supported_versions"`
	KeyShareGroups          []uint16  `json:"key_share_groups"`
	PSKModes                []uint16  `json:"psk_modes"`
	Extensions              []uint16  `json:"extensions"`
	CreatedAt               time.Time `json:"created_at"`
	UpdatedAt               time.Time `json:"updated_at"`
}

// Validate rejects a profile whose Name is the empty string. It leaves
// whitespace and handshake parameter lists as supplied, so transport consumers
// decide effective defaults and whether configured values produce a usable
// handshake.
func (p *TLSFingerprintProfile) Validate() error {
	if strings.TrimSpace(p.Name) == "" {
		return &ValidationError{Field: "name", Message: "name is required"}
	}
	return nil
}
