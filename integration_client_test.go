package unifi // nolint: testpackage

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// privateAPIForbidden is what the cloud connector answers a read-only Site Manager key on
// every Network path outside /proxy/network/integration/.
const privateAPIForbidden = `{"code":"forbidden","httpStatusCode":403,"message":"insufficient permissions: ` +
	`a read grant reaches each application's public integration API (/proxy/{app}/integration/) only; ` +
	`private application APIs need full access"}`

// newIntegrationOnlyConsole stands in for a console reached with a key that is granted the
// public Integration/v1 API only: integration paths answer, every other path is refused.
func newIntegrationOnlyConsole(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()

	requested := &[]string{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*requested = append(*requested, r.URL.Path)

		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.Header.Get("X-API-Key") != "read-only-key":
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == APIIntegrationInfoPath:
			_, _ = w.Write([]byte(`{"applicationVersion":"10.1.85"}`))
		case r.URL.Path == APIIntegrationSitesPath:
			_, _ = w.Write([]byte(`{"offset":0,"limit":200,"count":1,"totalCount":1,` +
				`"data":[{"id":"88f7af54-98f8-306a-a1c7-c9349722b1f6","internalReference":"default","name":"Default"}]}`))
		default:
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(privateAPIForbidden))
		}
	}))

	t.Cleanup(srv.Close)

	return srv, requested
}

// TestNewUnifiFailsWithIntegrationOnlyKey is the bug NewIntegrationClient exists to fix,
// pinned as a test: NewUnifi cannot construct a client for a key that is refused on the
// private Network API. If this ever starts passing, NewIntegrationClient's reason for
// existing has changed.
func TestNewUnifiFailsWithIntegrationOnlyKey(t *testing.T) {
	t.Parallel()

	srv, requested := newIntegrationOnlyConsole(t)

	_, err := NewUnifi(&Config{
		URL: srv.URL, APIKey: "read-only-key", DebugLog: discardLogs, ErrorLog: discardLogs,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "403")
	assert.Equal(t, []string{APIPrefixNew + APIStatusPath}, *requested)
}

func TestNewIntegrationClient(t *testing.T) {
	t.Parallel()

	srv, requested := newIntegrationOnlyConsole(t)

	c, err := NewIntegrationClient(&Config{
		// User and Pass are ignored: unpoller fills an unset user with a placeholder.
		URL: srv.URL, APIKey: "read-only-key", User: "unifipoller", Pass: "unifipoller",
		DebugLog: discardLogs, ErrorLog: discardLogs,
	})
	require.NoError(t, err)
	require.NotNil(t, c)

	a := assert.New(t)
	// No login and no /status: the one request is the Integration/v1 probe.
	a.True(c.new)
	a.Equal([]string{APIIntegrationInfoPath}, *requested)
	a.Nil(c.Jar)

	// ServerStatus must be populated: Unifi embeds *ServerStatus, so a nil one turns every
	// caller's c.ServerVersion into a panic.
	require.NotNil(t, c.ServerStatus)
	a.Equal("10.1.85", c.ServerVersion)
	a.True(c.Up.Val)

	sites, err := c.GetIntegrationSites()
	require.NoError(t, err)
	require.Len(t, sites, 1)
	a.Equal("default", sites[0].InternalReference)
}

func TestNewIntegrationClientRejectsBadConfig(t *testing.T) {
	t.Parallel()

	_, err := NewIntegrationClient(nil)
	require.ErrorIs(t, err, ErrNilConfig)

	// Integration/v1 is X-API-Key only; user/pass alone can never authenticate it.
	_, err = NewIntegrationClient(&Config{URL: "https://127.0.0.1", User: "ro-user", Pass: "secret"})
	require.ErrorIs(t, err, ErrAPIKeyRequired)
}

// TestNewIntegrationClientRefusedKey covers a key the Integration API does not accept. The
// client is still returned so callers can inspect it, matching NewUnifi's contract.
func TestNewIntegrationClientRefusedKey(t *testing.T) {
	t.Parallel()

	srv, _ := newIntegrationOnlyConsole(t)

	c, err := NewIntegrationClient(&Config{
		URL: srv.URL, APIKey: "wrong-key", DebugLog: discardLogs, ErrorLog: discardLogs,
	})
	require.Error(t, err)
	require.NotNil(t, c)
	assert.Contains(t, err.Error(), "unable to reach the Network Integration API")
}

// TestNewIntegrationClientPinsSSLCert covers the fingerprint loop NewIntegrationClient
// duplicates from NewUnifi. It writes into a slice newUnifi only allocates when SSLCert is
// non-empty, so an empty-cert regression there is an index panic rather than a failure
// elsewhere.
func TestNewIntegrationClientPinsSSLCert(t *testing.T) {
	t.Parallel()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"applicationVersion":"10.1.85"}`))
	}))
	t.Cleanup(srv.Close)

	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	require.NotNil(t, cert)

	c, err := NewIntegrationClient(&Config{
		URL: srv.URL, APIKey: "read-only-key", SSLCert: [][]byte{cert},
		DebugLog: discardLogs, ErrorLog: discardLogs,
	})
	require.NoError(t, err)
	require.NotNil(t, c)

	a := assert.New(t)
	a.Len(c.fingerprints, 1)
	a.NotNil(c.Transport)
	a.Equal("10.1.85", c.ServerVersion)
}
