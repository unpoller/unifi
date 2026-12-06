// Package unifi provides a set of types to unload (unmarshal) Ubiquiti UniFi
// controller data. Also provided are methods to easily get data for devices -
// things like access points and switches, and for clients - the things
// connected to those access points and switches. As a bonus, each device and
// client type provided has an attached method to create InfluxDB datapoints.
package unifi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"
)

var (
	ErrAuthenticationFailed = errors.New("authentication failed")
	ErrInvalidStatusCode    = errors.New("invalid status code from server")
	ErrEndpointNotFound     = errors.New("endpoint not found (404): removed in this controller version")
	ErrNoParams             = errors.New("requested PUT with no parameters")
	ErrInvalidSignature     = errors.New("certificate signature does not match")
	ErrNilUnifi             = errors.New("unifi client is nil")
	ErrTooManyRequests      = errors.New("429 too many requests")
	ErrNilConfig            = errors.New("config must not be nil")
	ErrAPIKeyUnsupported    = errors.New("api key authentication is not supported for this device")

	// Integration/v1 API sentinels.
	ErrAPIKeyRequired    = errors.New("integration/v1 API requires Config.APIKey to be set")
	ErrIncompleteResults = errors.New("integration/v1 API item count did not match server-reported totalCount")
)

// RateLimitError is returned when the controller responds with 429 Too Many Requests.
// Callers can use errors.Is(err, ErrTooManyRequests) and type-assert to get RetryAfter for backoff.
type RateLimitError struct {
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("429 too many requests (retry after %v)", e.RetryAfter)
}

func (e *RateLimitError) Unwrap() error {
	return ErrTooManyRequests
}

// NewUnifi creates a http.Client with authenticated cookies.
// Used to make additional, authenticated requests to the APIs.
// Start here.
func NewUnifi(config *Config) (*Unifi, error) {
	if config == nil {
		return nil, ErrNilConfig
	}

	var jar http.CookieJar

	var err error
	if config.APIKey == "" {
		jar, err = cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
		if err != nil {
			return nil, fmt.Errorf("creating cookiejar: %w", err)
		}
	}

	u := newUnifi(config, jar)

	for i, cert := range config.SSLCert {
		p, _ := pem.Decode(cert)
		if p == nil {
			continue
		}

		u.fingerprints[i] = fmt.Sprintf("%x", sha256.Sum256(p.Bytes))
	}

	if err := u.checkNewStyleAPI(); err != nil {
		return u, err
	}

	if err := u.Login(); err != nil {
		return u, err
	}

	if _, err := u.GetServerData(); err != nil {
		return u, fmt.Errorf("unable to get server version: %w", err)
	}

	return u, nil
}

func newUnifi(config *Config, jar http.CookieJar) *Unifi {
	config.URL = strings.TrimRight(config.URL, "/")

	if config.ErrorLog == nil {
		config.ErrorLog = discardLogs
	}

	if config.DebugLog == nil {
		config.DebugLog = discardLogs
	}

	client := &http.Client{
		Timeout: config.Timeout,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: !config.VerifySSL, // nolint: gosec
			},
			Proxy: http.ProxyFromEnvironment,
		},
	}

	if config.APIKey == "" {
		// old user/pass style use the cookie jar
		client.Jar = jar
	}

	u := &Unifi{
		Config: config,
		Client: client,
	}

	if len(config.SSLCert) > 0 {
		u.fingerprints = make(fingerprints, len(config.SSLCert))
		u.Transport = &http.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify:    true, // nolint: gosec
				VerifyPeerCertificate: u.verifyPeerCertificate,
			},
		}
	}

	return u
}

func (u *Unifi) verifyPeerCertificate(certs [][]byte, _ [][]*x509.Certificate) error {
	if len(u.fingerprints) == 0 {
		return nil
	}

	for _, cert := range certs {
		if u.fingerprints.Contains(fmt.Sprintf("%x", sha256.Sum256(cert))) {
			return nil
		}
	}

	return ErrInvalidSignature
}

// Login is a helper method. It can be called to grab a new authentication cookie.
func (u *Unifi) Login() error {
	loginPath := APIStatusPath
	params := ""

	if u.APIKey == "" {
		// Marshal so quotes, backslashes, and other JSON-special characters in
		// the password are escaped. String interpolation produces a body the
		// controller cannot parse (HTTP 500). See unpoller/unpoller#1090.
		encoded, err := json.Marshal(map[string]string{
			"username": u.User,
			"password": u.Pass,
		})
		if err != nil {
			return fmt.Errorf("encoding login credentials: %w", err)
		}

		params = string(encoded)
		loginPath = APILoginPath
	}

	start := time.Now()

	// magic login.
	req, err := u.UniReq(loginPath, params)
	if err != nil {
		return err
	}

	resp, err := u.Do(req)
	if err != nil {
		return fmt.Errorf("making request: %w", err)
	}

	defer resp.Body.Close() // we need no data here.

	_, _ = io.Copy(io.Discard, resp.Body) // avoid leaking.
	u.DebugLog("Requested %s: elapsed %v, returned %d bytes",
		req.URL, time.Since(start).Round(time.Millisecond), resp.ContentLength)

	if resp.StatusCode == http.StatusTooManyRequests {
		after := parseRetryAfter(resp.Header.Get("Retry-After"))

		return &RateLimitError{RetryAfter: after}
	}

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("(user: %s): %s (status: %s): %w",
			u.User, req.URL, resp.Status, ErrAuthenticationFailed)
	}

	// UDM/UniFi OS sends x-csrf-token (and sometimes x-updated-csrf-token) on the login
	// response. We must capture it here so subsequent /proxy/network/... requests succeed.
	// Without this, u.csrf stays empty and the controller returns 401 for read-only and
	// other accounts that rely on cookie + CSRF auth.
	if csrf := resp.Header.Get("x-csrf-token"); csrf != "" {
		u.csrf = csrf
	}

	if csrf := resp.Header.Get("x-updated-csrf-token"); csrf != "" {
		u.csrf = csrf
	}

	return nil
}

// parseRetryAfter parses the Retry-After header (seconds or HTTP-date). Returns a duration
// capped between 1s and 5m; default 60s if missing or unparseable.
func parseRetryAfter(s string) time.Duration {
	s = strings.TrimSpace(s)
	if s == "" {
		return 60 * time.Second
	}

	if sec, err := strconv.Atoi(s); err == nil && sec > 0 {
		d := time.Duration(sec) * time.Second
		if d > 5*time.Minute {
			return 5 * time.Minute
		}

		if d < time.Second {
			return time.Second
		}

		return d
	}

	if t, err := http.ParseTime(s); err == nil {
		d := time.Until(t)
		if d < time.Second {
			return time.Second
		}

		if d > 5*time.Minute {
			return 5 * time.Minute
		}

		return d
	}

	return 60 * time.Second
}

// Logout closes the current session.
func (u *Unifi) Logout() error {
	if u.APIKey != "" {
		// no need to logout on api-key auth
		return nil
	}

	// a post is needed for logout
	_, err := u.PostJSON(APILogoutPath)

	return err
}

// with the release of controller version 5.12.55 on UDM in Jan 2020 the api paths
// changed and broke this library. This function runs when `NewUnifi()` is called to
// check if this is a newer controller or not. If it is, we set new to true.
// Setting new to true makes the path() method return different (new) paths.
func (u *Unifi) checkNewStyleAPI() error {
	if u.APIKey != "" {
		// we are using api keys so this must be the new style api
		u.new = true
		u.DebugLog("Using NEW UniFi controller API paths given an API Key was provided")

		return nil
	}

	var (
		ctx    = context.Background()
		cancel func()
	)

	if u.Config.Timeout != 0 {
		ctx, cancel = context.WithTimeout(ctx, u.Config.Timeout)
		defer cancel()
	}

	u.DebugLog("Requesting %s/ to determine API paths", u.URL)

	req, err := http.NewRequestWithContext(ctx, "GET", u.URL+"/", nil)
	if err != nil {
		return fmt.Errorf("creating request: %w", err)
	}

	// We can't share these cookies with other requests, so make a new client.
	// Checking the return code on the first request so don't follow a redirect.
	client := &http.Client{
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: !u.VerifySSL}, // nolint: gosec
			Proxy:           http.ProxyFromEnvironment,
		},
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("making request: %w", err)
	}

	defer resp.Body.Close() // we need no data here.

	_, _ = io.Copy(io.Discard, resp.Body) // avoid leaking.

	if resp.StatusCode == http.StatusOK {
		// The new version returns a "200" for a / request.
		u.new = true
		u.DebugLog("Using NEW UniFi controller API paths for %s", req.URL)
	}

	// The old version returns a "302" (to /manage) for a / request
	return nil
}

// GetServerData sets the controller's version and UUID. Only call this if you
// previously called Login and suspect the controller version has changed.
func (u *Unifi) GetServerData() (*ServerStatus, error) {
	var response struct {
		Data ServerStatus `json:"meta"`
	}

	err := u.GetData(APIStatusPath, &response)
	if err != nil {
		return nil, err
	}

	u.ServerStatus = &response.Data

	// Network 10.x removed server_version from the /status endpoint.
	// Fall back to sysinfo to populate the version.
	if u.ServerVersion == "" {
		u.populateVersionFromSysinfo()
	}

	return u.ServerStatus, nil
}

// populateVersionFromSysinfo fetches the Network version from the sysinfo endpoint
// and stores it in ServerStatus. Used as a fallback when /status omits server_version.
func (u *Unifi) populateVersionFromSysinfo() {
	u.DebugLog("server_version absent from /status; falling back to sysinfo for version")

	version, err := u.sysinfoVersion("default")
	if err != nil && !errors.Is(err, ErrEndpointNotFound) {
		// The "default" site does not exist on every controller (for example after a
		// restore or on UniFi OS Server, where the only site can have a random
		// internal name). UniFi then answers 403 api.err.NoPermission. Retry with the
		// first site the logged-in user can see.
		if sites, sErr := u.GetSites(); sErr == nil {
			for _, site := range sites {
				if site == nil || site.Name == "" || site.Name == "default" {
					continue
				}

				u.DebugLog("populateVersionFromSysinfo: site \"default\" failed (%v); retrying with site %q", err, site.Name)
				version, err = u.sysinfoVersion(site.Name)

				break
			}
		}
	}

	switch {
	case errors.Is(err, ErrEndpointNotFound):
		// Older controllers that don't expose sysinfo return 404. This is expected;
		// ServerVersion stays empty and MajorVersion() returns 0.
		u.DebugLog("populateVersionFromSysinfo: sysinfo not available on this controller (404) — ServerVersion will be empty")
	case err != nil:
		u.ErrorLog("populateVersionFromSysinfo: %v — ServerVersion will be empty, version-gated behavior may be incorrect", err)
	case version == "":
		u.DebugLog("populateVersionFromSysinfo: sysinfo returned no entries — ServerVersion will be empty")
	default:
		u.ServerVersion = version
		u.DebugLog("populateVersionFromSysinfo: resolved ServerVersion to %q", u.ServerVersion)
	}
}

// sysinfoVersion returns the Network application version reported by the sysinfo
// endpoint of the given site, or an empty string if the response has no entries.
func (u *Unifi) sysinfoVersion(site string) (string, error) {
	var response struct {
		Data []struct {
			Version string `json:"version"`
		} `json:"data"`
	}

	if err := u.GetData(fmt.Sprintf(APISysinfoPath, site), &response); err != nil {
		return "", err
	}

	if len(response.Data) == 0 {
		return "", nil
	}

	return response.Data[0].Version, nil
}

// GetData makes a unifi request and unmarshals the response into a provided pointer.
func (u *Unifi) GetData(apiPath string, v any, params ...string) error {
	if u == nil {
		return ErrNilUnifi
	}

	start := time.Now()

	body, err := u.GetJSON(apiPath, params...)
	if err != nil {
		return err
	}

	u.DebugLog("Requested %s: elapsed %v, returned %d bytes",
		u.URL+u.path(apiPath), time.Since(start).Round(time.Millisecond), len(body))

	return json.Unmarshal(body, v)
}

// PutData makes a unifi request and unmarshals the response into a provided pointer.
func (u *Unifi) PutData(apiPath string, v any, params ...string) error {
	start := time.Now()

	body, err := u.PutJSON(apiPath, params...)
	if err != nil {
		return err
	}

	u.DebugLog("Requested %s: elapsed %v, returned %d bytes",
		u.URL+u.path(apiPath), time.Since(start).Round(time.Millisecond), len(body))

	return json.Unmarshal(body, v)
}

// UniReq is a small helper function that adds an Accept header.
// Use this if you're unmarshalling UniFi data into custom types.
// And if you're doing that... sumbut a pull request with your new struct. :)
// This is a helper method that is exposed for convenience.
func (u *Unifi) UniReq(apiPath string, params string) (*http.Request, error) {
	var (
		req *http.Request
		err error
	)

	switch apiPath = u.path(apiPath); params {
	case "":
		req, err = http.NewRequest(http.MethodGet, u.URL+apiPath, nil)
	default:
		req, err = http.NewRequest(http.MethodPost, u.URL+apiPath, bytes.NewBufferString(params))
	}

	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}

	u.setHeaders(req, params)

	return req, nil
}

// UniReqPut is the Put call equivalent to UniReq.
func (u *Unifi) UniReqPut(apiPath string, params string) (*http.Request, error) {
	if params == "" {
		return nil, ErrNoParams
	}

	apiPath = u.path(apiPath)

	req, err := http.NewRequest(http.MethodPut, u.URL+apiPath, bytes.NewBufferString(params)) //nolint:noctx
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}

	u.setHeaders(req, params)

	return req, nil
}

// UniReqPost is the Post call equivalent to UniReq.
func (u *Unifi) UniReqPost(apiPath string, params string) (*http.Request, error) {
	apiPath = u.path(apiPath)

	req, err := http.NewRequest(http.MethodPost, u.URL+apiPath, bytes.NewBufferString(params)) //nolint:noctx
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}

	u.setHeaders(req, params)

	return req, nil
}

// GetJSON returns the raw JSON from a path. This is useful for debugging.
func (u *Unifi) GetJSON(apiPath string, params ...string) ([]byte, error) {
	if u == nil {
		return nil, ErrNilUnifi
	}

	req, err := u.UniReq(apiPath, strings.Join(params, " "))
	if err != nil {
		return []byte{}, err
	}

	return u.do(req)
}

// PutJSON uses a PUT call and returns the raw JSON in the same way as GetData
// Use this if you want to change data via the REST API.
func (u *Unifi) PutJSON(apiPath string, params ...string) ([]byte, error) {
	req, err := u.UniReqPut(apiPath, strings.Join(params, " "))
	if err != nil {
		return []byte{}, err
	}

	return u.do(req)
}

// PostJSON uses a POST call and returns the raw JSON in the same way as GetData
// Use this if you want to change data via the REST API.
func (u *Unifi) PostJSON(apiPath string, params ...string) ([]byte, error) {
	req, err := u.UniReqPost(apiPath, strings.Join(params, " "))
	if err != nil {
		return []byte{}, err
	}

	return u.do(req)
}

// Probe performs a GET request to the given API path and returns the HTTP status code.
// It does not return an error for non-2xx responses; use this for endpoint discovery.
func (u *Unifi) Probe(apiPath string, params ...string) (int, error) {
	req, err := u.UniReq(apiPath, strings.Join(params, " "))
	if err != nil {
		return 0, fmt.Errorf("creating request: %w", err)
	}

	var (
		cancel func()
		ctx    = context.Background()
	)

	if u.Config.Timeout != 0 {
		ctx, cancel = context.WithTimeout(ctx, u.Config.Timeout)
		defer cancel()
	}

	resp, err := u.Do(req.WithContext(ctx))
	if err != nil {
		return 0, fmt.Errorf("making request: %w", err)
	}

	defer resp.Body.Close()

	_, _ = io.Copy(io.Discard, resp.Body)

	return resp.StatusCode, nil
}

func (u *Unifi) do(req *http.Request) ([]byte, error) {
	var (
		cancel func()
		ctx    = context.Background()
	)

	if u.Config.Timeout != 0 {
		ctx, cancel = context.WithTimeout(ctx, u.Config.Timeout)
		defer cancel()
	}

	resp, err := u.Do(req.WithContext(ctx))
	if err != nil {
		return []byte{}, fmt.Errorf("making request: %w", err)
	}

	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return body, fmt.Errorf("reading response: %w", err)
	}

	// Decompression failures on error responses must not mask the HTTP status:
	// a 4xx/5xx with a malformed gzip body must still surface as the right
	// status-aware error so callers (and any retry logic) can react. On 2xx,
	// decompression is the only way to get usable JSON, so failures are fatal.
	//
	// Some upstreams (notably the UniFi Site Manager when fronting Cloud
	// Hosted consoles) gzip the body but strip Content-Encoding, leaving the
	// Go transport unable to decompress it. See unpoller/unpoller#997.
	decompressed, decErr := maybeDecompressGzip(body)
	if decErr != nil && resp.StatusCode < 400 {
		return body, fmt.Errorf("decoding response from %s: %w", req.URL, decErr)
	}

	if decErr != nil {
		// Status-aware error wins below, but record the decode failure so a
		// misbehaving upstream emitting corrupt gzip on error responses is not
		// invisible during diagnosis. body is left as the original raw bytes.
		u.DebugLog("gzip decode failed for %s (status %d), returning raw body: %v",
			req.URL, resp.StatusCode, decErr)
	} else {
		body = decompressed
	}

	// Save the returned CSRF header.
	if csrf := resp.Header.Get("x-csrf-token"); csrf != "" {
		u.csrf = resp.Header.Get("x-csrf-token")
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		after := parseRetryAfter(resp.Header.Get("Retry-After"))

		return body, &RateLimitError{RetryAfter: after}
	}

	if resp.StatusCode == http.StatusNotFound {
		err = fmt.Errorf("%s: %w", req.URL, ErrEndpointNotFound)
	} else if resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("%s: %s: %w", req.URL, resp.Status, ErrInvalidStatusCode)
	}

	return body, err
}

func (u *Unifi) setHeaders(req *http.Request, params string) {
	// Protect's Integration API authenticates with its own key, independent of the
	// Network session. Everything else keeps the existing cookie/CSRF or APIKey behavior.
	protectKey := u.ProtectAPIKey
	if protectKey == "" {
		protectKey = u.APIKey
	}

	switch {
	case strings.HasPrefix(req.URL.Path, APIProtectIntegrationPrefix) && protectKey != "":
		req.Header.Set("X-API-Key", protectKey)
	case u.APIKey != "":
		req.Header.Set("X-API-Key", u.APIKey)
	default:
		// Add the saved CSRF header.
		req.Header.Set("X-CSRF-Token", u.csrf)
	}

	req.Header.Add("Accept", "application/json")
	req.Header.Add("Content-Type", "application/json; charset=utf-8")

	if u.Jar != nil {
		parsedURL, _ := url.Parse(req.URL.String())
		u.DebugLog("Requesting %s, with params: %v, cookies: %d", req.URL, params != "", len(u.Jar.Cookies(parsedURL)))
	} else {
		u.DebugLog("Requesting %s, with params: %v,", req.URL, params != "")
	}
}
