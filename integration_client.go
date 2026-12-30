package unifi

import (
	"crypto/sha256"
	"encoding/pem"
	"fmt"
)

// NewIntegrationClient creates a client that talks to the Network application through its
// public Integration/v1 API only. Start here when the API key cannot reach the private
// Network API; keep using NewUnifi for a key or account that can.
//
// This is deliberately not NewUnifi: that constructor logs in and finishes with
// GetServerData(), and with an API key both are a GET of /status -- rewritten by path() to
// /proxy/network/status, a private Network endpoint. A key that is only granted the public
// Integration API is refused there. The case this exists for is a read-only UniFi Site
// Manager API key used through the cloud connector (api.ui.com): it is answered on
// /proxy/network/integration/ and gets 403 "private application APIs need full access"
// everywhere else, so NewUnifi can never return a usable client for it. This mirrors
// NewProtectClient in protect.go, which skips the same probe for a different reason.
//
// Config.APIKey is required: Integration/v1 authenticates with the X-API-Key header only.
// Config.User and Config.Pass are ignored and no login is attempted.
//
// Only the Integration/v1 getters work on the returned client. Everything served by the
// private API (GetSites, GetClients, GetDevices, ...) fails the same way NewUnifi would have.
//
// The returned client's ServerStatus.ServerVersion holds the Network application version
// reported by Integration/v1; ServerStatus.UUID stays empty, as only /status reports it.
func NewIntegrationClient(config *Config) (*Unifi, error) {
	if config == nil {
		return nil, ErrNilConfig
	}

	if config.APIKey == "" {
		return nil, ErrAPIKeyRequired
	}

	u := newUnifi(config, nil)

	for i, cert := range config.SSLCert {
		p, _ := pem.Decode(cert)
		if p == nil {
			continue
		}

		u.fingerprints[i] = fmt.Sprintf("%x", sha256.Sum256(p.Bytes))
	}

	// An API key always means the new-style API (see checkNewStyleAPI).
	u.new = true

	// Prove the key is accepted before handing back a client, the way NewUnifi proves it
	// with GetServerData. Populating ServerStatus is not cosmetic: Unifi embeds
	// *ServerStatus, so leaving it nil makes u.ServerVersion a nil dereference for callers.
	info, err := u.GetIntegrationInfo()
	if err != nil {
		return u, fmt.Errorf("unable to reach the Network Integration API: %w", err)
	}

	u.ServerStatus = &ServerStatus{Up: *NewFlexBool(true), ServerVersion: info.ApplicationVersion}

	return u, nil
}
