package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Stocist/discard/internal/models"
	"github.com/google/uuid"
)

// fakeUserRepo is an in-memory auth.UserRepo keyed by Tailscale ID. Create
// enforces the same limits as the users table (see 001_initial_schema.sql).
type fakeUserRepo struct {
	users map[string]*models.User
}

func tooLong(value *string, max int) bool {
	return value != nil && utf8.RuneCountInString(*value) > max
}

func (r *fakeUserRepo) GetByTailscaleID(_ context.Context, tailscaleID string) (*models.User, error) {
	if u, ok := r.users[tailscaleID]; ok {
		return u, nil
	}
	return nil, sql.ErrNoRows
}

func (r *fakeUserRepo) Create(_ context.Context, u *models.User) error {
	if r.users == nil {
		r.users = make(map[string]*models.User)
	}
	// username VARCHAR(32) UNIQUE, display_name VARCHAR(64), avatar_path VARCHAR(512)
	if tooLong(&u.Username, 32) || tooLong(u.DisplayName, 64) || tooLong(u.AvatarPath, 512) {
		return errors.New("ERROR: value too long for type character varying (SQLSTATE 22001)")
	}
	for _, existing := range r.users {
		if existing.Username == u.Username {
			return errors.New(`ERROR: duplicate key value violates unique constraint "users_username_key" (SQLSTATE 23505)`)
		}
	}
	u.ID = uuid.New()
	r.users[*u.TailscaleID] = u
	return nil
}

func (r *fakeUserRepo) DevAutoJoinServers(context.Context, uuid.UUID) error { return nil }

// whoisProfile is the part of a Tailscale user profile the server reads.
type whoisProfile struct {
	ID            int64
	DisplayName   string
	ProfilePicURL string
}

// fakeWhoisServer stands in for the Tailscale local API. profiles maps the
// queried address to the Tailscale user profile that owns it.
func fakeWhoisServer(t *testing.T, profiles map[string]whoisProfile) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		profile, ok := profiles[r.URL.Query().Get("addr")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"UserProfile": profile})
	}))
	t.Cleanup(srv.Close)
	return srv
}

const (
	victimAddr   = "100.64.0.1"
	attackerAddr = "100.64.0.2:5555"
)

func whoisForTwoUsers(t *testing.T) (*httptest.Server, *fakeUserRepo) {
	t.Helper()
	whois := fakeWhoisServer(t, map[string]whoisProfile{
		victimAddr:   {ID: 1, DisplayName: "user"},
		attackerAddr: {ID: 2, DisplayName: "user"},
	})
	victimID, attackerID := "1", "2"
	repo := &fakeUserRepo{users: map[string]*models.User{
		victimID:   {ID: uuid.New(), Username: "victim", TailscaleID: &victimID},
		attackerID: {ID: uuid.New(), Username: "attacker", TailscaleID: &attackerID},
	}}
	return whois, repo
}

// A client that connects straight to the server port (not through the local
// `tailscale serve` proxy) must be identified by its own connection address.
// Trusting its X-Forwarded-For header would let it sign in as anyone.
func TestTailscaleAuthIgnoresForwardedForFromRemotePeer(t *testing.T) {
	whois, repo := whoisForTwoUsers(t)

	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.RemoteAddr = attackerAddr
	req.Header.Set("X-Forwarded-For", victimAddr)

	user, err := tailscaleAuth(context.Background(), repo, whois.Client(), req, whois.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if user.Username != "attacker" {
		t.Fatalf("authenticated as %q, want the connecting user %q", user.Username, "attacker")
	}
}

// Behind `tailscale serve` the connection comes from loopback and the real
// client address is only available in X-Forwarded-For.
func TestTailscaleAuthUsesForwardedForFromLoopbackProxy(t *testing.T) {
	for _, proxyAddr := range []string{"127.0.0.1:40000", "[::1]:40000"} {
		t.Run(proxyAddr, func(t *testing.T) {
			whois, repo := whoisForTwoUsers(t)

			req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
			req.RemoteAddr = proxyAddr
			req.Header.Set("X-Forwarded-For", victimAddr)

			user, err := tailscaleAuth(context.Background(), repo, whois.Client(), req, whois.URL, "")
			if err != nil {
				t.Fatal(err)
			}
			if user.Username != "victim" {
				t.Fatalf("authenticated as %q, want the forwarded user %q", user.Username, "victim")
			}
		})
	}
}

// The middleware must reject, not impersonate, when a remote peer forges the header
// and its own address is unknown to Tailscale.
func TestMiddlewareRejectsForgedForwardedFor(t *testing.T) {
	whois, repo := whoisForTwoUsers(t)
	t.Setenv("DISCARD_DEV", "")
	t.Setenv("TAILSCALE_SOCK", "")
	t.Setenv("TAILSCALE_API_TOKEN", "")
	t.Setenv("TAILSCALE_API_URL", whois.URL)

	var served string
	handler := Middleware(repo)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served = UserFromContext(r.Context()).Username
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.RemoteAddr = "203.0.113.9:1234"
	req.Header.Set("X-Forwarded-For", victimAddr)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized || served != "" {
		t.Fatalf("status = %d, served as %q; want 401 and no user", rec.Code, served)
	}
	if !strings.Contains(rec.Body.String(), "authentication failed") {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}
}

// An empty dev_user cookie (set by visiting /?dev_user=) must fall back to the
// default dev user instead of panicking on every request.
func TestDevUserToleratesEmptyCookie(t *testing.T) {
	repo := &fakeUserRepo{}
	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.AddCookie(&http.Cookie{Name: "dev_user", Value: ""})

	user, err := devUser(context.Background(), repo, req)
	if err != nil {
		t.Fatal(err)
	}
	if user.TailscaleID == nil || *user.TailscaleID != "dev-local" {
		t.Fatalf("dev user = %+v, want the default dev-local identity", user)
	}
}

// firstVisit signs in a user the server has never seen, as the middleware does.
func firstVisit(t *testing.T, repo *fakeUserRepo, profile whoisProfile) (*models.User, error) {
	t.Helper()
	const addr = "100.64.0.9:4000"
	whois := fakeWhoisServer(t, map[string]whoisProfile{addr: profile})
	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.RemoteAddr = addr
	return tailscaleAuth(context.Background(), repo, whois.Client(), req, whois.URL, "")
}

// The Tailscale display name becomes the username, which the users table caps
// at 32 characters (64 for the display name). A longer name must be shortened
// to fit; otherwise the insert fails and that person can never sign in.
func TestTailscaleAuthFitsLongProfileIntoUserColumns(t *testing.T) {
	longName := "Maximilian Alexander von Hohenzollern-Sigmaringen" // 49 characters
	veryLongName := strings.Repeat("Añadido ", 10)                  // 80 characters, multi-byte

	t.Run("long display name", func(t *testing.T) {
		user, err := firstVisit(t, &fakeUserRepo{}, whoisProfile{ID: 7, DisplayName: longName})
		if err != nil {
			t.Fatalf("first sign-in failed: %v", err)
		}
		if got := utf8.RuneCountInString(user.Username); got > 32 || !strings.HasPrefix(longName, user.Username) {
			t.Errorf("username = %q (%d characters), want a prefix of the name within 32", user.Username, got)
		}
		if user.DisplayName == nil || *user.DisplayName != longName {
			t.Errorf("display name = %v, want the full %q (it fits in 64)", user.DisplayName, longName)
		}
	})

	t.Run("very long multi-byte display name", func(t *testing.T) {
		user, err := firstVisit(t, &fakeUserRepo{}, whoisProfile{ID: 8, DisplayName: veryLongName})
		if err != nil {
			t.Fatalf("first sign-in failed: %v", err)
		}
		if !utf8.ValidString(user.Username) || !utf8.ValidString(*user.DisplayName) {
			t.Errorf("truncation split a multi-byte character: %q / %q", user.Username, *user.DisplayName)
		}
		if got := utf8.RuneCountInString(*user.DisplayName); got > 64 || got < 60 {
			t.Errorf("display name has %d characters, want it cut to (just under) 64", got)
		}
		if got := utf8.RuneCountInString(user.Username); got > 32 || got < 28 {
			t.Errorf("username has %d characters, want it cut to (just under) 32", got)
		}
	})

	t.Run("username taken by another long name", func(t *testing.T) {
		repo := &fakeUserRepo{}
		if _, err := firstVisit(t, repo, whoisProfile{ID: 7, DisplayName: longName}); err != nil {
			t.Fatal(err)
		}
		user, err := firstVisit(t, repo, whoisProfile{ID: 9, DisplayName: longName})
		if err != nil {
			t.Fatalf("second user with the same long name could not sign in: %v", err)
		}
		if got := utf8.RuneCountInString(user.Username); got > 32 {
			t.Errorf("deduplicated username = %q (%d characters), want at most 32", user.Username, got)
		}
	})

	t.Run("oversized profile picture URL", func(t *testing.T) {
		pic := "https://example.com/" + strings.Repeat("a", 600)
		user, err := firstVisit(t, &fakeUserRepo{}, whoisProfile{ID: 10, DisplayName: "Pat", ProfilePicURL: pic})
		if err != nil {
			t.Fatalf("first sign-in failed: %v", err)
		}
		if user.AvatarPath != nil {
			t.Errorf("avatar = %q, want none when the URL does not fit", *user.AvatarPath)
		}
	})
}
