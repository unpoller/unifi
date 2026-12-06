package unifi // nolint: testpackage

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

// On controllers without a "default" site (e.g. UniFi OS Server, where the only
// site can have a random internal name) sysinfo for "default" answers
// 403 api.err.NoPermission. The version lookup must retry with a real site.
func TestPopulateVersionFromSysinfoSiteFallback(t *testing.T) {
	t.Parallel()

	requested := []string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = append(requested, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/api/s/default/stat/sysinfo":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"meta":{"rc":"error","msg":"api.err.NoPermission"},"data":[]}`))
		case "/api/stat/sites":
			_, _ = w.Write([]byte(`{"meta":{"rc":"ok"},"data":[{"name":"rq28r4a3","desc":"Blaustein"}]}`))
		case "/api/s/rq28r4a3/stat/sysinfo":
			_, _ = w.Write([]byte(sysinfoBody))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	u := &Unifi{
		Client:       &http.Client{},
		Config:       &Config{URL: srv.URL, DebugLog: discardLogs, ErrorLog: discardLogs},
		ServerStatus: &ServerStatus{},
	}

	u.populateVersionFromSysinfo()

	a := assert.New(t)
	a.Equal("9.9.9", u.ServerVersion)
	a.Equal([]string{"/api/s/default/stat/sysinfo", "/api/stat/sites", "/api/s/rq28r4a3/stat/sysinfo"}, requested)
}

// When the "default" site exists, no extra requests are made.
func TestPopulateVersionFromSysinfoDefaultSite(t *testing.T) {
	t.Parallel()

	c, requested := sysinfoClient(t, sysinfoBody)
	c.ServerStatus = &ServerStatus{}

	c.populateVersionFromSysinfo()

	assert.Equal(t, "9.9.9", c.ServerVersion)
	assert.Equal(t, []string{"/api/s/default/stat/sysinfo"}, *requested)
}
