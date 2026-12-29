package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/mail"
	"net/netip"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"

	"github.com/gowthamgts/cronpad/internal/id"
	"github.com/gowthamgts/cronpad/internal/store"
	"github.com/gowthamgts/cronpad/internal/store/sqlitegen"
)

const (
	argonTime    uint32 = 2
	argonMemory  uint32 = 19 * 1024 // 19 MiB (OWASP recommended baseline)
	argonThreads uint8  = 1
	argonKeyLen  uint32 = 32
	minPassword  int    = 10
	maxPassword  int    = 128
)

// dummyHash is verified when a login email is unknown so timing does not leak account existence.
var dummyHash = "$argon2id$v=19$m=19456,t=2,p=1$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// HashPassword encodes password using Argon2id in PHC string format.
func HashPassword(password string) (string, error) {
	if len(password) < minPassword || len(password) > maxPassword {
		return "", fmt.Errorf("password must be between %d and %d characters", minPassword, maxPassword)
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("password salt: %w", err)
	}
	sum := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(sum)), nil
}

// VerifyPassword checks password against an Argon2id PHC hash in constant time.
func VerifyPassword(password, encoded string) bool {
	if len(password) == 0 || len(password) > maxPassword {
		return false
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false
	}
	var memory, iterations uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &iterations, &threads); err != nil || memory == 0 || iterations == 0 || threads == 0 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) < 8 {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(want) == 0 {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, iterations, memory, threads, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

func decodeAuthJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		Error(w, 400, "validation_failed", "invalid JSON")
		return false
	}
	if dec.Decode(new(any)) != io.EOF {
		Error(w, 400, "validation_failed", "expected one JSON object")
		return false
	}
	return true
}

func parseAuthEmail(raw string) (string, string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	addr, err := mail.ParseAddress(trimmed)
	if err != nil || addr.Address != trimmed {
		return "", "", fmt.Errorf("valid email address required")
	}
	local, domain, ok := strings.Cut(trimmed, "@")
	if !ok || local == "" || domain == "" {
		return "", "", fmt.Errorf("valid email address required")
	}
	return trimmed, domain, nil
}

func (s *Service) emailDomainAllowed(domain string) bool {
	if len(s.Config.AllowedEmailDomains) == 0 {
		return true
	}
	for _, d := range s.Config.AllowedEmailDomains {
		if strings.EqualFold(domain, d) {
			return true
		}
	}
	return false
}

func (s *Service) registerPassword(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.Config.Password.Enabled {
		Error(w, 404, "not_found", "password authentication is not enabled")
		return
	}
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
		Name     string `json:"name"`
	}
	if !decodeAuthJSON(w, r, &in) {
		return
	}
	email, domain, err := parseAuthEmail(in.Email)
	if err != nil {
		Error(w, 400, "validation_failed", err.Error())
		return
	}
	if !s.emailDomainAllowed(domain) {
		Error(w, 403, "forbidden", "email domain not allowed")
		return
	}
	if len(in.Password) < minPassword || len(in.Password) > maxPassword {
		Error(w, 400, "validation_failed", "password must be "+strconv.Itoa(minPassword)+" to "+strconv.Itoa(maxPassword)+" characters")
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name, _, _ = strings.Cut(email, "@")
	}
	if len(name) > 200 {
		Error(w, 400, "validation_failed", "name must be at most 200 characters")
		return
	}
	hash, err := HashPassword(in.Password)
	if err != nil {
		Error(w, 400, "validation_failed", err.Error())
		return
	}

	ctx := r.Context()
	var user sqlitegen.User
	var workspaceID string
	var errConflict = errors.New("account already exists")
	err = s.Store.WithTx(ctx, store.Control, func(tx store.Tx) error {
		if _, err := tx.Control.UserByEmail(ctx, email); err == nil {
			return errConflict
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if !s.Config.AllowSignup {
			exists, err := tx.Control.HasUsers(ctx)
			if err != nil {
				return err
			}
			if exists != 0 {
				return ErrSignupClosed
			}
		}
		now := s.Clock.Now()
		uid, err := id.New("usr", now)
		if err != nil {
			return err
		}
		wid, err := id.New(id.Workspace, now)
		if err != nil {
			return err
		}
		if err = tx.Control.InsertUser(ctx, sqlitegen.InsertUserParams{ID: uid, Email: email, Name: sql.NullString{String: name, Valid: true}, CreatedAt: now.UnixMilli()}); err != nil {
			return err
		}
		if err = tx.Control.CreateWorkspace(ctx, sqlitegen.CreateWorkspaceParams{ID: wid, Name: name + "'s workspace", Slug: strings.ToLower(wid), Plan: "free", CreatedAt: now.UnixMilli()}); err != nil {
			return err
		}
		if err = tx.Control.SeedDevMember(ctx, sqlitegen.SeedDevMemberParams{UserID: uid, WorkspaceID: wid}); err != nil {
			return err
		}
		if err = tx.Control.LinkIdentity(ctx, sqlitegen.LinkIdentityParams{Provider: "password", Subject: email, UserID: uid, CreatedAt: now.UnixMilli()}); err != nil {
			return err
		}
		if err = tx.Control.UpsertPasswordHash(ctx, sqlitegen.UpsertPasswordHashParams{UserID: uid, PasswordHash: hash, UpdatedAt: now.UnixMilli()}); err != nil {
			return err
		}
		user, err = tx.Control.UserByID(ctx, uid)
		if err != nil {
			return err
		}
		workspaceID = wid
		return nil
	})
	if err != nil {
		switch {
		case errors.Is(err, ErrSignupClosed):
			Error(w, 403, "forbidden", "sign-up is disabled on this server")
		case errors.Is(err, errConflict):
			Error(w, 409, "conflict", "an account with that email already exists")
		default:
			Error(w, 500, "internal", "cannot create account")
		}
		return
	}
	if err := s.auditSignup(ctx, workspaceID, "password", user); err != nil {
		slog.WarnContext(ctx, "signup audit failed", "user_id", user.ID, "error", err)
	}
	_ = s.Store.Control().TouchLogin(ctx, sqlitegen.TouchLoginParams{ID: user.ID, LastLoginAt: sql.NullInt64{Int64: s.Clock.Now().UnixMilli(), Valid: true}})
	if err := s.Login(ctx, w, r, user.ID); err != nil {
		Error(w, 500, "internal", "cannot create session")
		return
	}
	s.Sessions.Put(ctx, "provider", "password")
	w.WriteHeader(204)
}

func (s *Service) loginPassword(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.Config.Password.Enabled {
		Error(w, 404, "not_found", "password authentication is not enabled")
		return
	}
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !decodeAuthJSON(w, r, &in) {
		return
	}
	email := strings.ToLower(strings.TrimSpace(in.Email))
	if email == "" || in.Password == "" {
		Error(w, 400, "validation_failed", "email and password are required")
		return
	}
	ctx := r.Context()
	user, err := s.Store.ControlReader().UserByEmail(ctx, email)
	if err != nil {
		VerifyPassword(in.Password, dummyHash)
		Error(w, 401, "unauthorized", "invalid email or password")
		return
	}
	hash, err := s.Store.ControlReader().GetPasswordHash(ctx, user.ID)
	if err != nil {
		VerifyPassword(in.Password, dummyHash)
		Error(w, 401, "unauthorized", "invalid email or password")
		return
	}
	if !VerifyPassword(in.Password, hash) {
		Error(w, 401, "unauthorized", "invalid email or password")
		return
	}
	if user.DeactivatedAt.Valid {
		Error(w, 403, "forbidden", "account deactivated")
		return
	}
	_ = s.Store.Control().TouchLogin(ctx, sqlitegen.TouchLoginParams{ID: user.ID, LastLoginAt: sql.NullInt64{Int64: s.Clock.Now().UnixMilli(), Valid: true}})
	if err := s.Login(ctx, w, r, user.ID); err != nil {
		Error(w, 500, "internal", "cannot create session")
		return
	}
	s.Sessions.Put(ctx, "provider", "password")
	w.WriteHeader(204)
}

func (s *Service) fromTrustedProxy(remoteAddr string) bool {
	if len(s.TrustedProxies) == 0 {
		return false
	}
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, prefix := range s.TrustedProxies {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func (s *Service) loginProxy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.Config.Proxy.Enabled {
		Error(w, 404, "not_found", "reverse-proxy authentication is not enabled")
		return
	}
	if !s.fromTrustedProxy(r.RemoteAddr) {
		Error(w, 403, "forbidden", "request did not arrive from a trusted proxy")
		return
	}
	email, _, err := parseAuthEmail(r.Header.Get(s.Config.Proxy.EmailHeader))
	if err != nil {
		Error(w, 401, "unauthorized", "proxy identity header missing or invalid")
		return
	}
	name := ""
	if s.Config.Proxy.NameHeader != "" {
		name = strings.TrimSpace(r.Header.Get(s.Config.Proxy.NameHeader))
	}
	if name == "" {
		name, _, _ = strings.Cut(email, "@")
	}
	user, err := s.Account(r.Context(), "proxy", Profile{Subject: email, Email: email, Name: name, Verified: true})
	if err != nil {
		switch {
		case errors.Is(err, ErrSignupClosed):
			http.Redirect(w, r, "/login?error=signup_closed", http.StatusSeeOther)
		case errors.Is(err, ErrDomainNotAllowed):
			http.Redirect(w, r, "/login?error=domain_not_allowed", http.StatusSeeOther)
		default:
			Error(w, 403, "forbidden", "account access refused")
		}
		return
	}
	if err := s.Login(r.Context(), w, r, user.ID); err != nil {
		Error(w, 500, "internal", "cannot create session")
		return
	}
	s.Sessions.Put(r.Context(), "provider", "proxy")
	http.Redirect(w, r, "/", http.StatusFound)
}
