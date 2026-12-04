package authenticableClient

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/scrapfly/go-scrapfly"
	scrapflyprovider "github.com/scrapfly/scrapfly-mcp/pkg/provider/scrapfly"
)

var digestRegex = regexp.MustCompile(`^[a-fA-F0-9]{32}$`)

func IsDigestRegex(s string) bool {
	return digestRegex.MatchString(s)
}

type TokenInfo struct {
	Client *scrapfly.Client
	ApiKey string
}

var ErrInvalidToken = errors.New("invalid token")

// ErrRateLimited is the API refusing to check a key now.
var ErrRateLimited = errors.New("the API is rate limiting key checks")

type TokenVerifier func(ctx context.Context, req *http.Request) (*TokenInfo, error)

type tokenInfoKey struct{}

func TokenInfoFromContext(ctx context.Context) *TokenInfo {
	ti := ctx.Value(tokenInfoKey{})
	if ti == nil {
		return nil
	}
	return ti.(*TokenInfo)
}

func TokenInfoFromRequest(req *http.Request) *TokenInfo {
	return TokenInfoFromContext(req.Context())
}

// APIKeyVerifier authenticates each HTTP caller by its own API key, checked on the API the server was started with.
type APIKeyVerifier struct {
	Clients scrapflyprovider.ClientSettings
}

// Verify returns the caller's key and client once the API accepts the key. A key the API refuses (401, 403) is
// ErrInvalidToken, a 429 ErrRateLimited; an API that cannot be asked or answers another error is another error.
func (v APIKeyVerifier) Verify(ctx context.Context, req *http.Request) (*TokenInfo, error) {
	apiKey := parseForToken(req)
	client, err := v.Clients.NewClient(apiKey)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	if _, err := client.Account(); err != nil {
		var apiErr *scrapfly.APIError
		if !errors.As(err, &apiErr) {
			return nil, fmt.Errorf("could not verify the API key: %w", err)
		}
		switch apiErr.HTTPStatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return nil, fmt.Errorf("%w: the API did not accept the key", ErrInvalidToken)
		case http.StatusTooManyRequests:
			return nil, ErrRateLimited
		}
		return nil, fmt.Errorf("could not verify the API key: the API answered %d", apiErr.HTTPStatusCode)
	}
	return &TokenInfo{ApiKey: apiKey, Client: client}, nil
}

// ServeStreamable serves the MCP handler on /mcp to callers whose key the API accepts, and /ping to anyone.
func (v APIKeyVerifier) ServeStreamable(mcpHandler *mcp.StreamableHTTPHandler, httpAddr *string) {
	corsHandler := CorsMiddleware(RequireBearerToken(v.Verify)(mcpHandler))
	http.HandleFunc("/mcp", corsHandler.ServeHTTP)
	http.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("OK"))
	})
	log.Fatal(http.ListenAndServe(*httpAddr, nil))
}

func RequireBearerToken(apikeyVerifier TokenVerifier) func(http.Handler) http.Handler {
	return func(handler http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tokenInfo, errmsg, code := verify(r, apikeyVerifier)
			if code != 0 {
				http.Error(w, errmsg, code)
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), tokenInfoKey{}, tokenInfo))
			handler.ServeHTTP(w, r)
		})
	}
}

func parseForToken(req *http.Request) string {
	token := req.URL.Query().Get("key")
	if token != "" {
		return token
	}
	token = req.URL.Query().Get("apiKey")
	if token != "" {
		return token
	}
	authHeader := req.Header.Get("Authorization")
	fields := strings.Fields(authHeader)
	if len(fields) != 2 || strings.ToLower(fields[0]) != "bearer" {
		return ""
	}
	return fields[1]
}

func verify(req *http.Request, apikeyVerifier TokenVerifier) (_ *TokenInfo, errmsg string, code int) {

	token := parseForToken(req)
	if token == "" {
		return nil, "no api key", http.StatusUnauthorized
	}

	if !strings.HasPrefix(token, "scp-") && !IsDigestRegex(token) {
		return nil, fmt.Errorf("invalid token").Error(), http.StatusUnauthorized
	}

	tokenInfo, err := apikeyVerifier(req.Context(), req)
	if err != nil {
		if errors.Is(err, ErrInvalidToken) {
			return nil, err.Error(), http.StatusUnauthorized
		}
		if errors.Is(err, ErrRateLimited) {
			return nil, err.Error(), http.StatusTooManyRequests
		}
		return nil, err.Error(), http.StatusInternalServerError
	}
	return tokenInfo, "", 0
}

func CorsMiddleware(handler http.Handler) http.Handler {
	return func(handler http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, *")
			w.Header().Set("Access-Control-Expose-Headers", "mcp-session-id, mcp-protocol-version")
			if r.Method == "OPTIONS" {
				w.WriteHeader(http.StatusOK)
				return
			}
			handler.ServeHTTP(w, r)
		})
	}(handler)
}

func GetStreamableScrapflyClient(p *scrapflyprovider.ScrapflyToolProvider, ctx context.Context) (*scrapfly.Client, error) {
	TokenInfo := TokenInfoFromContext(ctx)
	if TokenInfo == nil {
		return nil, fmt.Errorf("client not found (missing token info)")
	}
	client := TokenInfo.Client
	if client == nil {
		return nil, fmt.Errorf("client not found")
	}
	return client, nil
}
