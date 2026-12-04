package authenticableClient

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	scrapflyprovider "github.com/scrapfly/scrapfly-mcp/pkg/provider/scrapfly"
)

const acceptedKey = "scp-test-accepted"

// apiServer answers /account as the API does: 200 for acceptedKey, 401 for any other key. It counts the calls it gets.
func apiServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/account" {
			t.Errorf("path = %q, want /account", r.URL.Path)
		}
		if r.URL.Query().Get("key") != acceptedKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	return server, &calls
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
	server, calls := apiServer(t)
	verifier := APIKeyVerifier{Clients: scrapflyprovider.ClientSettings{APIHost: server.URL, VerifySSL: true}}

	code, body := answer(verifier, "Bearer "+acceptedKey)

	if code != http.StatusOK || body != acceptedKey {
		t.Fatalf("answer = %d %q, want 200 with the caller's key", code, body)
	}
	if calls.Load() != 1 {
		t.Fatalf("configured host got %d calls, want 1", calls.Load())
	}
}

func TestPerRequestKeyAnswers(t *testing.T) {
	server, _ := apiServer(t)
	unreachable := httptest.NewServer(http.NotFoundHandler())
	unreachable.Close()

	cases := []struct {
		name          string
		host          string
		authorization string
		want          int
		bodyLacks     string
	}{
		{name: "no key", host: server.URL, want: http.StatusUnauthorized},
		{name: "a key the API refuses", host: server.URL, authorization: "Bearer scp-test-refused", want: http.StatusUnauthorized},
		{name: "a key that is no Scrapfly key", host: server.URL, authorization: "Bearer not-a-key", want: http.StatusUnauthorized},
		{name: "an API that cannot be reached, without echoing the key", host: unreachable.URL, authorization: "Bearer " + acceptedKey,
			want: http.StatusInternalServerError, bodyLacks: acceptedKey},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			verifier := APIKeyVerifier{Clients: scrapflyprovider.ClientSettings{APIHost: c.host, VerifySSL: true}}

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
