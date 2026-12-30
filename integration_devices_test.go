package unifi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/brianvoe/gofakeit/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/unpoller/unifi/v6"
)

func TestIntegrationDeviceStats(t *testing.T) {
	t.Parallel()

	var s unifi.IntegrationDeviceStats

	require.NoError(t, gofakeit.Struct(&s))
}

func TestIntegrationDeviceRadioStats(t *testing.T) {
	t.Parallel()

	var s unifi.IntegrationDeviceRadioStats

	require.NoError(t, gofakeit.Struct(&s))
}

func TestIntegrationDeviceUplinkStats(t *testing.T) {
	t.Parallel()

	var s unifi.IntegrationDeviceUplinkStats

	require.NoError(t, gofakeit.Struct(&s))
}

// The Integration/v1 API returns one "uplink" object and nests the radios under
// "interfaces". These are real response bodies (Network 11.1.65), heartbeat fields removed.
func TestIntegrationDeviceStatsDecodesAPIShape(t *testing.T) {
	t.Parallel()

	const accessPoint = `{"uptimeSec":1771318,"loadAverage1Min":0.01,"loadAverage5Min":0.03,` +
		`"loadAverage15Min":0.0,"cpuUtilizationPct":6.8,"memoryUtilizationPct":39.6,` +
		`"uplink":{"txRateBps":345320,"rxRateBps":71248},` +
		`"interfaces":{"radios":[{"frequencyGHz":2.4,"txRetriesPct":1.5},{"frequencyGHz":5,"txRetriesPct":0.0}]}}`

	var s unifi.IntegrationDeviceStats

	require.NoError(t, json.Unmarshal([]byte(accessPoint), &s))

	a := assert.New(t)
	a.InDelta(1771318, s.UptimeSec.Val, 0)
	a.InDelta(6.8, s.CPUUtilizationPct.Val, 0.001)

	require.Len(t, s.Uplinks, 1)
	a.InDelta(345320, s.Uplinks[0].TxRateBps.Val, 0)
	a.InDelta(71248, s.Uplinks[0].RxRateBps.Val, 0)

	require.Len(t, s.Radios, 2)
	a.InDelta(2.4, s.Radios[0].FrequencyGHz.Val, 0.001)
	a.InDelta(1.5, s.Radios[0].TxRetriesPct.Val, 0.001)

	// A gateway or switch has no radios: "interfaces" is an empty object.
	var gateway unifi.IntegrationDeviceStats

	require.NoError(t, json.Unmarshal([]byte(`{"uptimeSec":2731421,"uplink":{"txRateBps":1,"rxRateBps":2},"interfaces":{}}`), &gateway))
	a.Empty(gateway.Radios)
	require.Len(t, gateway.Uplinks, 1)
}

// The flat arrays the type was first written for keep decoding.
func TestIntegrationDeviceStatsDecodesFlatShape(t *testing.T) {
	t.Parallel()

	var s unifi.IntegrationDeviceStats

	require.NoError(t, json.Unmarshal([]byte(`{"deviceId":"dev-1","uptimeSec":10,`+
		`"uplinks":[{"txRateBps":1,"rxRateBps":2},{"txRateBps":3,"rxRateBps":4}],`+
		`"radios":[{"frequencyGHz":5,"txRetriesPct":2}]}`), &s))

	assert.Equal(t, "dev-1", s.DeviceID)
	assert.Len(t, s.Uplinks, 2)
	assert.Len(t, s.Radios, 1)
}

// The statistics response does not name its device, so the client fills DeviceID from the
// request. Without it every device's stats are indistinguishable.
func TestGetAllIntegrationDeviceStatsSetsDeviceID(t *testing.T) {
	t.Parallel()

	const site = "88f7af54-98f8-306a-a1c7-c9349722b1f6"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.URL.Path == unifi.APIIntegrationInfoPath:
			_, _ = w.Write([]byte(`{"applicationVersion":"11.1.65"}`))
		case strings.HasSuffix(r.URL.Path, "/devices"):
			_, _ = w.Write([]byte(`{"offset":0,"limit":200,"count":2,"totalCount":2,"data":[{"id":"dev-a","name":"Gateway","model":"UCG Ultra","macAddress":"aa:bb:cc:00:00:01"},{"id":"dev-b"}]}`))
		default:
			_, _ = w.Write([]byte(`{"uptimeSec":10,"uplink":{"txRateBps":1,"rxRateBps":2},"interfaces":{}}`))
		}
	}))
	t.Cleanup(srv.Close)

	c, err := unifi.NewIntegrationClient(&unifi.Config{URL: srv.URL, APIKey: "key"})
	require.NoError(t, err)

	stats, err := c.GetAllIntegrationDeviceStats(&unifi.IntegrationSite{ID: site, Name: "Default"})
	require.NoError(t, err)
	require.Len(t, stats, 2)
	assert.Equal(t, "dev-a", stats[0].DeviceID)
	assert.Equal(t, "dev-b", stats[1].DeviceID)

	// The statistics response names neither the device nor where it is: both come from the
	// device list, the site and the controller.
	assert.Equal(t, "Gateway", stats[0].Name)
	assert.Equal(t, "UCG Ultra", stats[0].Model)
	assert.Equal(t, "aa:bb:cc:00:00:01", stats[0].MAC)
	assert.Equal(t, "Default", stats[0].SiteName)
	assert.Equal(t, srv.URL, stats[0].SourceName)
	assert.Empty(t, stats[1].Name)
	assert.Equal(t, srv.URL, stats[1].SourceName)
}
