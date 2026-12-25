package services

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/ofstudio/twux/internal/config"
	"github.com/ofstudio/twux/internal/models"
	"github.com/ofstudio/twux/internal/store"
	"github.com/ofstudio/twux/internal/vk"
	"github.com/ofstudio/twux/pkg/noplog"
)

// ErrVKUserNotAllowed is returned when a VK user is not in ALLOWED_VK_USERS.
var ErrVKUserNotAllowed = errors.New("vk user is not allowed")

const vkLoginPrefix = "vk:"

// AuthService handles VK mini-app authentication and sessions.
type AuthService struct {
	cfg     config.Auth
	db      store.Store
	log     *slog.Logger
	allowed map[int64]struct{}
}

// NewAuthService creates a new AuthService.
func NewAuthService(cfg config.Auth, db store.Store) *AuthService {
	allowed := make(map[int64]struct{}, len(cfg.AllowedVKUsers))
	for _, id := range cfg.AllowedVKUsers {
		if id > 0 {
			allowed[id] = struct{}{}
		}
	}
	return &AuthService{cfg: cfg, db: db, log: noplog.Logger(), allowed: allowed}
}

// WithLogger sets the logger.
func (s *AuthService) WithLogger(log *slog.Logger) *AuthService {
	s.log = log
	return s
}

// IsAllowedVKUser reports whether the VK user ID is in ALLOWED_VK_USERS.
func (s *AuthService) IsAllowedVKUser(vkUserID int64) bool {
	_, ok := s.allowed[vkUserID]
	return ok
}

// UserAllowed reports whether the twux user belongs to an allowed VK user.
func (s *AuthService) UserAllowed(user models.User) bool {
	raw, ok := strings.CutPrefix(user.Login, vkLoginPrefix)
	if !ok {
		return false
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	return err == nil && s.IsAllowedVKUser(id)
}

// LoginVK creates a session for a user authenticated by verified VK launch params.
// Returns the session token and the CSRF token.
func (s *AuthService) LoginVK(_ context.Context, info vk.LaunchInfo) (token, csrf string, user models.User, err error) {
	if info.VKUserID <= 0 || !s.IsAllowedVKUser(info.VKUserID) {
		return "", "", models.User{}, ErrVKUserNotAllowed
	}
	user, err = s.db.UserUpsert(vkLoginPrefix + strconv.FormatInt(info.VKUserID, 10))
	if err != nil {
		return "", "", models.User{}, fmt.Errorf("failed to upsert vk user: %w", err)
	}
	token, err = randomToken(32)
	if err != nil {
		return "", "", models.User{}, fmt.Errorf("failed to generate session token: %w", err)
	}
	csrf, err = randomToken(32)
	if err != nil {
		return "", "", models.User{}, fmt.Errorf("failed to generate CSRF token: %w", err)
	}
	now := time.Now()
	session := models.Session{
		TokenHash: hashToken(token),
		UserID:    user.ID,
		CSRFToken: csrf,
		CreatedAt: now.Unix(),
		ExpiresAt: now.Add(s.cfg.SessionTTL).Unix(),
	}
	if err = s.db.SessionCreate(session); err != nil {
		return "", "", models.User{}, fmt.Errorf("failed to create session: %w", err)
	}
	if err := s.db.SessionDeleteExpired(); err != nil {
		s.log.Warn("[auth] failed to delete expired sessions: " + err.Error())
	}
	s.log.Info("[auth] vk session created", "user_id", user.ID, "vk_user_id", info.VKUserID)
	return token, csrf, user, nil
}

// VerifySession returns the session for the given token.
// Returns [store.ErrNotFound] if the token is invalid or expired.
func (s *AuthService) VerifySession(_ context.Context, token string) (models.Session, error) {
	if token == "" {
		return models.Session{}, store.ErrNotFound
	}
	return s.db.SessionGet(hashToken(token))
}

// User returns the user by ID.
func (s *AuthService) User(_ context.Context, id int64) (models.User, error) {
	return s.db.UserGet(id)
}

// hashToken returns the SHA-256 hex digest of the session token.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// randomToken generates a random hex-encoded token of n bytes.
func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
