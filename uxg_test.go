package unifi_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/unpoller/unifi/v6"
)

func TestUXGDecodesUpgradable(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		json string
		want bool
	}{
		{json: `{"type":"uxg","upgradable":true}`, want: true},
		{json: `{"type":"uxg","upgradable":false}`, want: false},
	} {
		var u unifi.UXG
		require.NoError(t, json.Unmarshal([]byte(tc.json), &u))
		assert.Equal(t, tc.want, u.Upgradable.Val, tc.json)
	}
}
