package authenticableClient

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	scrapflyprovider "github.com/scrapfly/scrapfly-mcp/pkg/provider/scrapfly"
)

const acceptedKey = "scp-test-accepted"

// fakeAPI answers /account as the API does: 200 for acceptedKey, its refusal status for any other key. It counts the
// calls and the connections it gets.
type fakeAPI struct {
	*httptest.Server
	calls       atomic.Int32
	connections atomic.Int32
}

// newFakeAPI starts a fakeAPI refusing other keys with refusal, over TLS when secure.
func newFakeAPI(t *testing.T, refusal int, secure bool) *fakeAPI {
	t.Helper()
	api := &fakeAPI{}
	api.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.calls.Add(1)
		if r.URL.Path != "/account" {
			t.Errorf("path = %q, want /account", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("key") != acceptedKey {
			w.WriteHeader(refusal)
			w.Write([]byte(`{"message": "refused"}`))
			return
		}
		w.Write([]byte(`{}`))
	}))
	api.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			api.connections.Add(1)
		}
	}
	if secure {
		api.StartTLS()
	} else {
		api.Start()
	}
	t.Cleanup(api.Close)
	return api
}

// answer is the status and body the authenticated handler gives a request carrying header Authorization.
func answer(verifier APIKeyVerifier, authorization string) (int, string) {
	handler := RequireBearerToken(verifier.Verify)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		info := TokenInfoFromRequest(r)
		if info == nil || info.Client == nil {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		w.Write([]byte(info.ApiKey))
	}))
	request := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder.Code, strings.TrimSpace(recorder.Body.String())
}

func TestPerRequestKeyIsCheckedOnTheConfiguredAPIHost(t *testing.T) {
	api := newFakeAPI(t, http.StatusUnauthorized, false)
	verifier := APIKeyVerifier{Clients: scrapflyprovider.NewClientSettings(api.URL, "", true)}

	code, body := answer(verifier, "Bearer "+acceptedKey)

	if code != http.StatusOK || body != acceptedKey {
		t.Fatalf("answer = %d %q, want 200 with the caller's key", code, body)
	}
	if api.calls.Load() != 1 {
		t.Fatalf("configured host got %d calls, want 1", api.calls.Load())
	}
}

func TestPerRequestKeysShareTheConnectionsToTheAPI(t *testing.T) {
	api := newFakeAPI(t, http.StatusUnauthorized, false)
	verifier := APIKeyVerifier{Clients: scrapflyprovider.NewClientSettings(api.URL, "", true)}

	for range 3 {
		if code, body := answer(verifier, "Bearer "+acceptedKey); code != http.StatusOK {
			t.Fatalf("answer = %d %q, want 200", code, body)
		}
	}

	if api.connections.Load() != 1 {
		t.Fatalf("3 key checks opened %d connections to the API, want 1", api.connections.Load())
	}
}

func TestPerRequestKeyAnswers(t *testing.T) {
	cases := []struct {
		name          string
		refusal       int
		secure        bool
		unreachable   bool
		verifySSL     bool
		authorization string
		want          int
		bodyLacks     string
	}{
		{name: "no key", want: http.StatusUnauthorized},
		{name: "a key the API refuses", authorization: "Bearer scp-test-refused", want: http.StatusUnauthorized},
		{name: "a key the API forbids", refusal: http.StatusForbidden, authorization: "Bearer scp-test-refused",
			want: http.StatusUnauthorized},
		{name: "a key that is no Scrapfly key", authorization: "Bearer not-a-key", want: http.StatusUnauthorized},
		{name: "an API that rate limits the check", refusal: http.StatusTooManyRequests, authorization: "Bearer scp-test-other",
			want: http.StatusTooManyRequests},
		{name: "an API that fails, without echoing the key", refusal: http.StatusServiceUnavailable,
			authorization: "Bearer scp-test-other", want: http.StatusInternalServerError, bodyLacks: "scp-test-other"},
		{name: "an API that cannot be reached, without echoing the key", unreachable: true,
			authorization: "Bearer " + acceptedKey, want: http.StatusInternalServerError, bodyLacks: acceptedKey},
		{name: "an API whose certificate is not trusted, with verification", secure: true, verifySSL: true,
			authorization: "Bearer " + acceptedKey, want: http.StatusInternalServerError, bodyLacks: acceptedKey},
		{name: "an API whose certificate is not trusted, without verification", secure: true,
			authorization: "Bearer " + acceptedKey, want: http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			refusal := c.refusal
			if refusal == 0 {
				refusal = http.StatusUnauthorized
			}
			api := newFakeAPI(t, refusal, c.secure)
			if c.unreachable {
				api.Close()
			}
			verifier := APIKeyVerifier{Clients: scrapflyprovider.NewClientSettings(api.URL, "", c.verifySSL || !c.secure)}

			code, body := answer(verifier, c.authorization)

			if code != c.want {
				t.Fatalf("status = %d (%q), want %d", code, body, c.want)
			}
			if c.bodyLacks != "" && strings.Contains(body, c.bodyLacks) {
				t.Fatalf("body %q holds %q", body, c.bodyLacks)
			}
		})
	}
}
