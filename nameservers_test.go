package unifi_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/unpoller/unifi/v6"
)

func TestNameserversUnmarshalJSON(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		in   string
		want unifi.Nameservers
	}{
		"strings": {`["192.0.2.1", "2001:db8::53"]`, unifi.Nameservers{"192.0.2.1", "2001:db8::53"}},
		"objects": {
			`[{"address":"2001:db8::53","in_use":true,"type":"dynamic"},{"address":"192.0.2.1","in_use":false,"type":"dynamic"}]`,
			unifi.Nameservers{"2001:db8::53", "192.0.2.1"},
		},
		"mixed":         {`["192.0.2.1", {"address":"192.0.2.2"}]`, unifi.Nameservers{"192.0.2.1", "192.0.2.2"}},
		"empty entries": {`["", null, {}, {"address":null}]`, unifi.Nameservers{}},
		"empty":         {`[]`, unifi.Nameservers{}},
		"null":          {`null`, nil},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var got unifi.Nameservers

			require.NoError(t, json.Unmarshal([]byte(test.in), &got))
			assert.Equal(t, test.want, got)
		})
	}

	for _, in := range []string{`[5]`, `"192.0.2.1"`, `[{"address":5}]`} {
		var got unifi.Nameservers

		require.Error(t, json.Unmarshal([]byte(in), &got), in)
	}
}

func TestNameserverObjectsInSiteAndUplink(t *testing.T) {
	t.Parallel()

	const nameservers = `"nameservers":[{"address":"192.0.2.53","in_use":true,"type":"dynamic"}]`

	want := unifi.Nameservers{"192.0.2.53"}

	var site unifi.Site

	require.NoError(t, json.Unmarshal([]byte(`{"health":[{"subsystem":"wlan"},{"subsystem":"wan",`+nameservers+`}]}`), &site))
	require.Len(t, site.Health, 2)
	assert.Equal(t, want, site.Health[1].Nameservers)

	var uplink unifi.Uplink

	require.NoError(t, json.Unmarshal([]byte(`{`+nameservers+`}`), &uplink))
	assert.Equal(t, want, uplink.Nameservers)
}
