package unifi

import (
	"encoding/json"
	"fmt"
)

// GetIntegrationDeviceStats returns statistics for a single device from the Integration/v1 API.
func (u *Unifi) GetIntegrationDeviceStats(site *IntegrationSite, deviceID string) (*IntegrationDeviceStats, error) {
	if u == nil {
		return nil, ErrNilUnifi
	}

	if u.APIKey == "" {
		return nil, ErrAPIKeyRequired
	}

	if site == nil {
		return nil, ErrNoSiteProvided
	}

	if site.ID == "" {
		return nil, fmt.Errorf("site %q has an empty ID; cannot construct Integration/v1 API path", site.Name)
	}

	if deviceID == "" {
		return nil, fmt.Errorf("deviceID must not be empty")
	}

	u.DebugLog("Polling Integration/v1 for device stats, site %s device %s", site.Name, deviceID)

	path := fmt.Sprintf(APIIntegrationDeviceStatsPath, site.ID, deviceID)

	body, err := u.GetJSON(path)
	if err != nil {
		return nil, fmt.Errorf("fetching device stats for site %s device %s: %w", site.Name, deviceID, err)
	}

	var stats IntegrationDeviceStats

	if err := json.Unmarshal(body, &stats); err != nil {
		return nil, fmt.Errorf("parsing device stats for site %s device %s: %w", site.Name, deviceID, err)
	}

	// The response does not name its device: the ID is only in the request path. Without
	// this every device's stats carry an empty DeviceID and cannot be told apart.
	if stats.DeviceID == "" {
		stats.DeviceID = deviceID
	}

	return &stats, nil
}

// UnmarshalJSON accepts the statistics as the Integration/v1 API returns them: one "uplink"
// object and the radios nested under "interfaces", e.g.
//
//	{"uptimeSec":1771318,"uplink":{"txRateBps":0,"rxRateBps":0},
//	 "interfaces":{"radios":[{"frequencyGHz":5,"txRetriesPct":0.0}]}}
//
// They are stored in Uplinks and Radios. The flat "uplinks" and "radios" arrays this type
// was first written for still decode, and win when both shapes are present.
func (s *IntegrationDeviceStats) UnmarshalJSON(data []byte) error {
	type plain IntegrationDeviceStats

	nested := struct {
		*plain
		Uplink     *IntegrationDeviceUplinkStats `json:"uplink"`
		Interfaces struct {
			Radios []IntegrationDeviceRadioStats `json:"radios"`
		} `json:"interfaces"`
	}{plain: (*plain)(s)}

	if err := json.Unmarshal(data, &nested); err != nil {
		return err
	}

	if len(s.Radios) == 0 {
		s.Radios = nested.Interfaces.Radios
	}

	if len(s.Uplinks) == 0 && nested.Uplink != nil {
		s.Uplinks = []IntegrationDeviceUplinkStats{*nested.Uplink}
	}

	return nil
}

// GetAllIntegrationDeviceStats returns statistics for all devices in a site.
// If fetching stats for a device fails, partial results collected so far are returned alongside the error.
func (u *Unifi) GetAllIntegrationDeviceStats(site *IntegrationSite) ([]*IntegrationDeviceStats, error) {
	if u == nil {
		return nil, ErrNilUnifi
	}

	if u.APIKey == "" {
		return nil, ErrAPIKeyRequired
	}

	if site == nil {
		return nil, ErrNoSiteProvided
	}

	if site.ID == "" {
		return nil, fmt.Errorf("site %q has an empty ID; cannot construct Integration/v1 API path", site.Name)
	}

	u.DebugLog("Polling Integration/v1 for all device stats, site %s", site.Name)

	type integrationDeviceID struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Model string `json:"model"`
		MAC   string `json:"macAddress"`
	}

	devPath := fmt.Sprintf(APIIntegrationDevicesPath, site.ID)

	devices, err := getIntegrationList[integrationDeviceID](u, devPath)
	if err != nil {
		return nil, fmt.Errorf("fetching device list for site %s: %w", site.Name, err)
	}

	result := make([]*IntegrationDeviceStats, 0, len(devices))

	skipped := 0

	for _, dev := range devices {
		if dev.ID == "" {
			skipped++

			continue
		}

		stats, err := u.GetIntegrationDeviceStats(site, dev.ID)
		if err != nil {
			// DebugLog provides supplementary context; the returned error is the primary signal for the caller.
			if skipped > 0 {
				u.DebugLog("Skipped %d/%d devices with empty IDs in site %s before error", skipped, len(devices), site.Name)
			}

			return result, fmt.Errorf("fetching stats for device %s in site %s: %w", dev.ID, site.Name, err)
		}

		stats.Name = dev.Name
		stats.Model = dev.Model
		stats.MAC = dev.MAC
		stats.SiteName = site.Name
		stats.SourceName = u.URL

		result = append(result, stats)
	}

	// DebugLog rather than ErrorLog: an empty device ID is a server data quality issue (e.g.,
	// a device mid-adoption), not a code error. ErrorLog would produce false production alerts.
	if skipped > 0 {
		u.DebugLog("Skipped %d/%d devices with empty IDs in site %s", skipped, len(devices), site.Name)
	}

	return result, nil
}
