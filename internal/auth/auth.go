package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	"server-cost-analyser/internal/config"
	"server-cost-analyser/internal/db"
)

const (
	SessionCookieName  = "dct_session"
	LoginWindowSeconds = 300
	LoginMaxFailures   = 5
)

type SessionData struct {
	Username  string `json:"u"`
	LoginAt   int64  `json:"t"`
	CSRFToken string `json:"c"`
}

func HashPassword(plain string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(plain), 12)
	return string(b), err
}

func VerifyPassword(plain, hash string) bool {
	if plain == "" || hash == "" {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(plain)) == nil
}

func SyncAdminCredentials(store *db.Store, username, password string) error {
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return nil
	}
	now := time.Now().Unix()
	var id int64
	var existingHash string
	err := store.DB.QueryRow("SELECT id, password_hash FROM admin_users WHERE username = ?", username).Scan(&id, &existingHash)
	if err == nil {
		if VerifyPassword(password, existingHash) {
			return nil
		}
		newHash, err := HashPassword(password)
		if err != nil {
			return err
		}
		_, err = store.DB.Exec("UPDATE admin_users SET password_hash = ?, updated_at = ? WHERE id = ?", newHash, now, id)
		return err
	}
	if err != sql.ErrNoRows {
		return err
	}
	newHash, err := HashPassword(password)
	if err != nil {
		return err
	}
	_, err = store.DB.Exec("INSERT INTO admin_users (username, password_hash, updated_at) VALUES (?, ?, ?)", username, newHash, now)
	return err
}

func AuthenticateAdmin(store *db.Store, username, password string) bool {
	if username == "" || password == "" {
		return false
	}
	var hash string
	err := store.DB.QueryRow("SELECT password_hash FROM admin_users WHERE username = ?", strings.TrimSpace(username)).Scan(&hash)
	if err != nil {
		// Dummy check to reduce timing differences
		_, _ = bcrypt.GenerateFromPassword([]byte("dummy"), 4)
		return false
	}
	return VerifyPassword(password, hash)
}

func GetClientIP(r *http.Request) string {
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		parts := strings.Split(xff, ",")
		if p := strings.TrimSpace(parts[0]); p != "" {
			return p
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func CheckLoginRateLimit(store *db.Store, ip string) (bool, int64) {
	now := time.Now().Unix()
	cutoff := now - LoginWindowSeconds
	rows, err := store.DB.Query(
		"SELECT timestamp FROM auth_attempts WHERE ip_address = ? AND success = 0 AND timestamp >= ? ORDER BY timestamp ASC",
		ip, cutoff,
	)
	if err != nil {
		return true, 0
	}
	defer rows.Close()
	var times []int64
	for rows.Next() {
		var ts int64
		if err := rows.Scan(&ts); err == nil {
			times = append(times, ts)
		}
	}
	if len(times) >= LoginMaxFailures {
		retry := (times[0] + LoginWindowSeconds) - now
		if retry < 1 {
			retry = 1
		}
		return false, retry
	}
	return true, 0
}

func RecordAuthAttempt(store *db.Store, ip string, success bool) {
	now := time.Now().Unix()
	if success {
		_, _ = store.DB.Exec("DELETE FROM auth_attempts WHERE ip_address = ? AND success = 0", ip)
	}
	sVal := 0
	if success {
		sVal = 1
	}
	_, _ = store.DB.Exec("INSERT INTO auth_attempts (ip_address, timestamp, success) VALUES (?, ?, ?)", ip, now, sVal)
	_, _ = store.DB.Exec("DELETE FROM auth_attempts WHERE timestamp < ?", now-86400)
}

func randomToken(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func signSession(payload []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func SetSessionCookie(w http.ResponseWriter, cfg config.Config, username string) {
	sess := SessionData{
		Username:  username,
		LoginAt:   time.Now().Unix(),
		CSRFToken: randomToken(24),
	}
	raw, _ := json.Marshal(sess)
	val := signSession(raw, cfg.SecretKey)
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    val,
		Path:     "/",
		MaxAge:   int(cfg.SessionTimeout),
		HttpOnly: true,
		Secure:   cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
}

func ClearSessionCookie(w http.ResponseWriter, cfg config.Config) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
}

func GetValidSession(r *http.Request, cfg config.Config) (*SessionData, bool) {
	c, err := r.Cookie(SessionCookieName)
	if err != nil || c.Value == "" {
		return nil, false
	}
	parts := strings.Split(c.Value, ".")
	if len(parts) != 2 {
		return nil, false
	}
	payload, err1 := base64.RawURLEncoding.DecodeString(parts[0])
	sig, err2 := base64.RawURLEncoding.DecodeString(parts[1])
	if err1 != nil || err2 != nil {
		return nil, false
	}
	mac := hmac.New(sha256.New, []byte(cfg.SecretKey))
	mac.Write(payload)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return nil, false
	}
	var sess SessionData
	if err := json.Unmarshal(payload, &sess); err != nil {
		return nil, false
	}
	if sess.Username == "" || (time.Now().Unix()-sess.LoginAt) > cfg.SessionTimeout {
		return nil, false
	}
	return &sess, true
}

func ValidateCSRF(r *http.Request, sess *SessionData) bool {
	if sess == nil || sess.CSRFToken == "" {
		return false
	}
	provided := r.Header.Get("X-CSRF-Token")
	if provided == "" {
		provided = r.FormValue("_csrf_token")
	}
	return hmac.Equal([]byte(sess.CSRFToken), []byte(provided))
}
