package httpsrv

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Historical cookie names. HTTPS sessions keep javsp_web_session (Secure) so an
// upgrade does not log users out; HTTP uses a distinct non-Secure name.
const (
	SESSION_COOKIE      = "javsp_web_session"
	HTTP_SESSION_COOKIE = "javsp_web_session_http"
	SessionTTLSeconds   = 60 * 60 * 12
)

// SESSION_COOKIES mirrors auth.SESSION_COOKIES: (secure name, http name).
var SESSION_COOKIES = []string{SESSION_COOKIE, HTTP_SESSION_COOKIE}

// PBKDF2Iterations matches hashlib.pbkdf2_hmac("sha256", ..., 240_000).
const PBKDF2Iterations = 240000

// HTTPError is an HTTPException equivalent: a status, a Chinese detail string
// and optional response headers (login limiter Retry-After).
type HTTPError struct {
	Status  int
	Detail  string
	Headers map[string]string
}

func (e *HTTPError) Error() string { return e.Detail }

// ErrHTTP builds an HTTPError without headers.
func ErrHTTP(status int, detail string) *HTTPError {
	return &HTTPError{Status: status, Detail: detail}
}

func newRandomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	return hex.EncodeToString(buf)
}

// PBKDF2SHA256 computes the 32-byte PBKDF2-HMAC-SHA256 block (RFC 2898), the
// single block hashlib.pbkdf2_hmac returns for SHA-256.
func PBKDF2SHA256(password, salt []byte, iterations int) []byte {
	prf := hmac.New(sha256.New, password)
	prf.Write(salt)
	prf.Write([]byte{0, 0, 0, 1})
	u := prf.Sum(nil)
	t := make([]byte, len(u))
	copy(t, u)
	for i := 1; i < iterations; i++ {
		prf.Reset()
		prf.Write(u)
		u = prf.Sum(u[:0])
		for j := range t {
			t[j] ^= u[j]
		}
	}
	return t
}

// PBKDF2SHA256Hex returns the lowercase hex digest stored in users.json.
func PBKDF2SHA256Hex(password, salt string, iterations int) string {
	return hex.EncodeToString(PBKDF2SHA256([]byte(password), []byte(salt), iterations))
}

// HashPasswordWithSalt returns the exact storage.py format
// pbkdf2_sha256$<salt>$<hex> for a supplied salt.
func HashPasswordWithSalt(password, salt string) string {
	return "pbkdf2_sha256$" + salt + "$" + PBKDF2SHA256Hex(password, salt, PBKDF2Iterations)
}

// HashPassword generates a 16-byte hex salt (secrets.token_hex(16)) and hashes.
func HashPassword(password string) string {
	return HashPasswordWithSalt(password, newRandomHex(16))
}

// VerifyPassword reproduces storage.verify_password byte for byte.
func VerifyPassword(password, encoded string) bool {
	parts := strings.SplitN(encoded, "$", 3)
	if len(parts) != 3 || parts[0] != "pbkdf2_sha256" {
		return false
	}
	actual := PBKDF2SHA256Hex(password, parts[1], PBKDF2Iterations)
	return subtle.ConstantTimeCompare([]byte(actual), []byte(parts[2])) == 1
}

// SessionCookieName returns the cookie name for the request scheme.
func SessionCookieName(secure bool) string {
	if secure {
		return SESSION_COOKIE
	}
	return HTTP_SESSION_COOKIE
}

// SessionToken implements auth.session_token: prefer the cookie written for
// this scheme, then fall back to the historical other name.
func SessionToken(cookies map[string]string, secure bool) string {
	preferred, fallback := SESSION_COOKIE, HTTP_SESSION_COOKIE
	if !secure {
		preferred, fallback = HTTP_SESSION_COOKIE, SESSION_COOKIE
	}
	if value := cookies[preferred]; value != "" {
		return value
	}
	return cookies[fallback]
}

// SessionRecord is the in-memory tuple (user_id, auth_version, expiry).
type SessionRecord struct {
	UserID      string
	AuthVersion string
	Expiry      float64
}

// SessionStore is the process-local session map. Restarting logs everyone out,
// exactly like the current Python implementation; both listeners share one
// Server and therefore one store.
type SessionStore struct {
	mu       sync.RWMutex
	sessions map[string]SessionRecord
	Clock    func() time.Time
}

// NewSessionStore returns an empty in-memory session store.
func NewSessionStore() *SessionStore {
	return &SessionStore{sessions: map[string]SessionRecord{}, Clock: time.Now}
}

func (s *SessionStore) nowSeconds() float64 {
	clock := s.Clock
	if clock == nil {
		clock = time.Now
	}
	return float64(clock().UnixNano()) / 1e9
}

// Create binds a new token to the exact account snapshot whose password was
// verified (user_id + auth_version). Tokens are 32 random bytes base64url no
// padding (secrets.token_urlsafe(32)).
func (s *SessionStore) Create(user User) string {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	token := base64.RawURLEncoding.EncodeToString(buf)
	s.mu.Lock()
	s.sessions[token] = SessionRecord{
		UserID:      user.UserID,
		AuthVersion: user.AuthVersion,
		Expiry:      s.nowSeconds() + SessionTTLSeconds,
	}
	s.mu.Unlock()
	return token
}

// Remove deletes one token.
func (s *SessionStore) Remove(token string) {
	if token == "" {
		return
	}
	s.mu.Lock()
	delete(s.sessions, token)
	s.mu.Unlock()
}

// Lookup returns a live record; an expired record is removed and reported absent.
func (s *SessionStore) Lookup(token string) (SessionRecord, bool) {
	if token == "" {
		return SessionRecord{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.sessions[token]
	if !ok {
		return SessionRecord{}, false
	}
	if record.Expiry <= s.nowSeconds() {
		delete(s.sessions, token)
		return SessionRecord{}, false
	}
	return record, true
}

// Exists reports whether a token is present (even if expired).
func (s *SessionStore) Exists(token string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.sessions[token]
	return ok
}

// Len returns the number of live tokens.
func (s *SessionStore) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.sessions)
}

// SetExpiryForTest adjusts one record's expiry (used by tests).
func (s *SessionStore) SetExpiryForTest(token string, expiry float64) {
	s.mu.Lock()
	if rec, ok := s.sessions[token]; ok {
		rec.Expiry = expiry
		s.sessions[token] = rec
	}
	s.mu.Unlock()
}

// User mirrors one users.json record.
type User struct {
	Username     string
	Password     string
	Role         string
	CreatedAt    string
	UserID       string
	AuthVersion  string
	DisplayName  string
	AvatarID     string
	CommentToken string
}

// UserStore is the auth dependency on persisted accounts.
type UserStore interface {
	FindUser(username string) (*User, bool)
	FindUserByID(userID string) (*User, bool)
	ListUsers() []*User
	UpsertUser(username, password, role string) (*User, error)
	DeleteUser(username string) bool
}

// MemoryUserStore is an in-memory UserStore with storage.upsert_user semantics.
type MemoryUserStore struct {
	mu    sync.RWMutex
	users map[string]*User
	order []string
	Salt  string // optional fixed salt for deterministic tests
}

// NewMemoryUserStore returns an empty account store.
func NewMemoryUserStore() *MemoryUserStore {
	return &MemoryUserStore{users: map[string]*User{}}
}

func (m *MemoryUserStore) hash(password string) string {
	if m.Salt != "" {
		return HashPasswordWithSalt(password, m.Salt)
	}
	return HashPassword(password)
}

// UpsertUser creates or updates an account. A non-empty password, a role change
// or a rename bumps auth_version; a no-op update leaves it untouched.
func (m *MemoryUserStore) UpsertUser(username, password, role string) (*User, error) {
	return m.UpsertUserWith(baseUserUpsert{Username: username, Password: password, Role: role})
}

type baseUserUpsert struct {
	Username    string
	Password    string
	Role        string
	OldUsername string
}

// RenameUser renames oldUsername to username, preserving user_id and revoking sessions.
func (m *MemoryUserStore) RenameUser(oldUsername, username, password, role string) (*User, error) {
	return m.UpsertUserWith(baseUserUpsert{Username: username, Password: password, Role: role, OldUsername: oldUsername})
}

// UpsertUserWith runs the storage.upsert_user rules including old_username rename.
func (m *MemoryUserStore) UpsertUserWith(in baseUserUpsert) (*User, error) {
	if in.Role == "" {
		in.Role = "operator"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	lookup := in.Username
	if in.OldUsername != "" {
		lookup = in.OldUsername
	}
	existing, ok := m.users[lookup]
	if !ok {
		u := &User{
			Username:    in.Username,
			Password:    m.hash(in.Password),
			Role:        in.Role,
			CreatedAt:   NowISO(),
			UserID:      newRandomHex(16),
			AuthVersion: newRandomHex(16),
		}
		if _, dup := m.users[in.Username]; dup {
			return nil, fmt.Errorf("用户名已存在")
		}
		m.users[in.Username] = u
		m.order = append(m.order, in.Username)
		return cloneUser(u), nil
	}
	if in.Password != "" || existing.Username != in.Username || existing.Role != in.Role {
		existing.AuthVersion = newRandomHex(16)
	}
	if existing.Username != in.Username {
		delete(m.users, existing.Username)
		for i, name := range m.order {
			if name == existing.Username {
				m.order[i] = in.Username
			}
		}
		existing.Username = in.Username
		m.users[in.Username] = existing
	}
	existing.Role = in.Role
	if in.Password != "" {
		existing.Password = m.hash(in.Password)
	}
	return cloneUser(existing), nil
}

// FindUser returns a copy of the account by username.
func (m *MemoryUserStore) FindUser(username string) (*User, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	u, ok := m.users[username]
	if !ok {
		return nil, false
	}
	return cloneUser(u), true
}

// FindUserByID returns a copy of the account by stable user_id.
func (m *MemoryUserStore) FindUserByID(userID string) (*User, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, u := range m.users {
		if u.UserID == userID {
			return cloneUser(u), true
		}
	}
	return nil, false
}

// ListUsers returns account copies in insertion order.
func (m *MemoryUserStore) ListUsers() []*User {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*User, 0, len(m.order))
	for _, name := range m.order {
		if u, ok := m.users[name]; ok {
			out = append(out, cloneUser(u))
		}
	}
	return out
}

// DeleteUser removes an account; the last account cannot be deleted.
func (m *MemoryUserStore) DeleteUser(username string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.users) <= 1 {
		return false
	}
	if _, ok := m.users[username]; !ok {
		return false
	}
	delete(m.users, username)
	for i, name := range m.order {
		if name == username {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
	return true
}

func cloneUser(u *User) *User {
	if u == nil {
		return nil
	}
	cp := *u
	return &cp
}

// FileUserStore reads/writes data/users.json with the same schema and seeding
// as storage.py (pre-seeded admin/admin when the file is absent).
type FileUserStore struct {
	Path string
	mu   sync.Mutex
}

// NewFileUserStore creates the file-backed store and seeds admin/admin.
func NewFileUserStore(path string) (*FileUserStore, error) {
	store := &FileUserStore{Path: path}
	if err := store.ensureSeed(); err != nil {
		return nil, err
	}
	return store, nil
}

type storedUser struct {
	Username     string `json:"username"`
	Password     string `json:"password"`
	Role         string `json:"role,omitempty"`
	CreatedAt    string `json:"created_at,omitempty"`
	UserID       string `json:"user_id,omitempty"`
	AuthVersion  string `json:"auth_version,omitempty"`
	DisplayName  string `json:"display_name,omitempty"`
	AvatarID     string `json:"avatar_id,omitempty"`
	CommentToken string `json:"comment_token,omitempty"`
}

func (s *FileUserStore) read() ([]storedUser, error) {
	raw, err := os.ReadFile(s.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var users []storedUser
	if err := json.Unmarshal(raw, &users); err != nil {
		return nil, err
	}
	return users, nil
}

func (s *FileUserStore) write(users []storedUser) error {
	raw, err := json.MarshalIndent(users, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writeFileAtomic(s.Path, raw, 0o600)
}

func (s *FileUserStore) ensureSeed() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ensureSeedLocked()
}

func (s *FileUserStore) ensureSeedLocked() error {
	users, err := s.read()
	if err != nil {
		return err
	}
	changed := false
	if len(users) == 0 {
		users = []storedUser{{
			Username: "admin", Password: HashPassword("admin"), Role: "admin",
			CreatedAt: NowISO(), UserID: newRandomHex(16), AuthVersion: newRandomHex(16),
		}}
		changed = true
	}
	for i := range users {
		if users[i].UserID == "" {
			users[i].UserID = newRandomHex(16)
			changed = true
		}
		if users[i].AuthVersion == "" {
			users[i].AuthVersion = newRandomHex(16)
			changed = true
		}
		if users[i].Role == "" {
			users[i].Role = "operator"
			changed = true
		}
	}
	if changed {
		return s.write(users)
	}
	return nil
}

func (u storedUser) toUser() *User {
	role := u.Role
	if role == "" {
		role = "operator"
	}
	return &User{
		Username: u.Username, Password: u.Password, Role: role, CreatedAt: u.CreatedAt,
		UserID: u.UserID, AuthVersion: u.AuthVersion, DisplayName: u.DisplayName,
		AvatarID: u.AvatarID, CommentToken: u.CommentToken,
	}
}

// FindUser implements UserStore.
func (s *FileUserStore) FindUser(username string) (*User, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureSeedLocked(); err != nil {
		return nil, false
	}
	users, err := s.read()
	if err != nil {
		return nil, false
	}
	for _, u := range users {
		if u.Username == username {
			return u.toUser(), true
		}
	}
	return nil, false
}

// FindUserByID implements UserStore.
func (s *FileUserStore) FindUserByID(userID string) (*User, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureSeedLocked(); err != nil {
		return nil, false
	}
	users, err := s.read()
	if err != nil {
		return nil, false
	}
	for _, u := range users {
		if u.UserID == userID {
			return u.toUser(), true
		}
	}
	return nil, false
}

// ListUsers implements UserStore.
func (s *FileUserStore) ListUsers() []*User {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureSeedLocked(); err != nil {
		return nil
	}
	users, _ := s.read()
	out := make([]*User, 0, len(users))
	for _, u := range users {
		out = append(out, u.toUser())
	}
	return out
}

// userPublicKeys is storage.list_users' membership filter; keys keep the
// stored item's insertion order and empty values are preserved (D9).
var userPublicKeys = map[string]bool{
	"username": true, "role": true, "created_at": true,
	"display_name": true, "avatar_id": true,
}

// ListUsersPublic mirrors storage.list_users exactly: each stored account is
// filtered to the public keys in file order, keeping keys whose value is ""
// (Python keeps every present key; the previous struct-based list dropped
// empty avatar_id/display_name/created_at and reordered keys).
func (s *FileUserStore) ListUsersPublic() []*OrderedMap {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureSeedLocked(); err != nil {
		return nil
	}
	raw, err := os.ReadFile(s.Path)
	if err != nil {
		return nil
	}
	parsed, err := ParseJSON(raw)
	if err != nil {
		return nil
	}
	list, ok := parsed.([]any)
	if !ok {
		return nil
	}
	out := make([]*OrderedMap, 0, len(list))
	for _, entry := range list {
		item, ok := entry.(*OrderedMap)
		if !ok || item == nil {
			continue
		}
		public := NewOrderedMap()
		for _, key := range item.Keys() {
			if !userPublicKeys[key] {
				continue
			}
			value, _ := item.Get(key)
			public.Set(key, value)
		}
		out = append(out, public)
	}
	return out
}

// UpsertUser implements UserStore.
func (s *FileUserStore) UpsertUser(username, password, role string) (*User, error) {
	return s.UpsertUserWith(baseUserUpsert{Username: username, Password: password, Role: role})
}

// UpsertUserWith mirrors storage.upsert_user including old_username rename.
func (s *FileUserStore) UpsertUserWith(in baseUserUpsert) (*User, error) {
	if in.Role == "" {
		in.Role = "operator"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureSeedLocked(); err != nil {
		return nil, err
	}
	users, err := s.read()
	if err != nil {
		return nil, err
	}
	lookup := in.Username
	if in.OldUsername != "" {
		lookup = in.OldUsername
	}
	existing := -1
	for i := range users {
		if users[i].Username == lookup {
			existing = i
			break
		}
	}
	if existing < 0 {
		for i := range users {
			if users[i].Username == in.Username {
				return nil, fmt.Errorf("用户名已存在")
			}
		}
		users = append(users, storedUser{
			Username: in.Username, Password: HashPassword(in.Password), Role: in.Role,
			CreatedAt: NowISO(), UserID: newRandomHex(16), AuthVersion: newRandomHex(16),
		})
		if err := s.write(users); err != nil {
			return nil, err
		}
		u := users[len(users)-1].toUser()
		return u, nil
	}
	u := &users[existing]
	if in.Password != "" || u.Username != in.Username || u.Role != in.Role {
		u.AuthVersion = newRandomHex(16)
	}
	u.Username = in.Username
	u.Role = in.Role
	if in.Password != "" {
		u.Password = HashPassword(in.Password)
	}
	if err := s.write(users); err != nil {
		return nil, err
	}
	return u.toUser(), nil
}

// DeleteUser implements UserStore.
func (s *FileUserStore) DeleteUser(username string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureSeedLocked(); err != nil {
		return false
	}
	users, err := s.read()
	if err != nil || len(users) <= 1 {
		return false
	}
	filtered := make([]storedUser, 0, len(users)-1)
	for _, u := range users {
		if u.Username != username {
			filtered = append(filtered, u)
		}
	}
	if len(filtered) == len(users) {
		return false
	}
	return s.write(filtered) == nil
}

// LoginLimiter mirrors login_security.LoginLimiter: reserve before hashing,
// refund successes, never evict live failures to admit attacker-controlled keys.
type LoginLimiter struct {
	IPLimit       int
	UsernameLimit int
	Window        float64
	MaxKeys       int
	Clock         func() float64
	mu            sync.Mutex
	buckets       map[limiterKey]*limiterBucket
}

type limiterKey struct {
	kind  string
	value string
}

type limiterBucket struct {
	failures []float64
	pending  int
}

// NewLoginLimiter returns the production defaults (30/IP, 10 per username+IP, 300s, 4096 keys).
func NewLoginLimiter() *LoginLimiter {
	return &LoginLimiter{
		IPLimit: 30, UsernameLimit: 10, Window: 300, MaxKeys: 4096,
		Clock:   func() float64 { return float64(time.Now().UnixNano()) / 1e9 },
		buckets: map[limiterKey]*limiterBucket{},
	}
}

func (l *LoginLimiter) now() float64 {
	clock := l.Clock
	if clock == nil {
		clock = func() float64 { return float64(time.Now().UnixNano()) / 1e9 }
	}
	return clock()
}

func (l *LoginLimiter) prune(bucket *limiterBucket, now float64) {
	cutoff := now - l.Window
	for len(bucket.failures) > 0 && bucket.failures[0] <= cutoff {
		bucket.failures = bucket.failures[1:]
	}
}

func rejectLogin(seconds float64) *HTTPError {
	retry := int(math.Ceil(seconds))
	if retry < 1 {
		retry = 1
	}
	return &HTTPError{
		Status:  429,
		Detail:  "登录失败次数过多，请稍后重试",
		Headers: map[string]string{"Retry-After": strconv.Itoa(retry)},
	}
}

// Attempt reserves one login attempt for (ip, username). The returned release
// callback must be called with the attempt outcome; a nil error plus callback
// means admission succeeded. On rejection the error is a 429 HTTPError.
func (l *LoginLimiter) Attempt(clientIP, username string) (func(bool), *HTTPError) {
	// Scope the username bucket to the client IP: failures from one address
	// must not lock a known account for every other client (lockout DoS).
	// The IP bucket still bounds username guessing from a single address.
	keys := [2]limiterKey{{"ip", clientIP}, {"username", clientIP + "\x00" + username}}
	limits := [2]int{l.IPLimit, l.UsernameLimit}
	if limits[0] <= 0 {
		limits[0] = 30
	}
	if limits[1] <= 0 {
		limits[1] = 10
	}
	window := l.Window
	if window <= 0 {
		window = 300
	}
	maxKeys := l.MaxKeys
	if maxKeys <= 0 {
		maxKeys = 4096
	}

	l.mu.Lock()
	if l.buckets == nil {
		l.buckets = map[limiterKey]*limiterBucket{}
	}
	now := l.now()
	for i, key := range keys {
		bucket := l.buckets[key]
		if bucket != nil {
			l.prune(bucket, now)
			if len(bucket.failures)+bucket.pending >= limits[i] {
				wait := 1.0
				if len(bucket.failures) > 0 {
					wait = bucket.failures[0] + window - now
				}
				l.mu.Unlock()
				return nil, rejectLogin(wait)
			}
		}
	}
	missing := 0
	for _, key := range keys {
		if _, ok := l.buckets[key]; !ok {
			missing++
		}
	}
	if len(l.buckets)+missing > maxKeys {
		for key, bucket := range l.buckets {
			l.prune(bucket, now)
			if bucket.pending == 0 && len(bucket.failures) == 0 {
				delete(l.buckets, key)
			}
		}
		missing = 0
		for _, key := range keys {
			if _, ok := l.buckets[key]; !ok {
				missing++
			}
		}
		if len(l.buckets)+missing > maxKeys {
			l.mu.Unlock()
			return nil, rejectLogin(window)
		}
	}
	admitted := make([]*limiterBucket, 0, 2)
	for _, key := range keys {
		bucket := l.buckets[key]
		if bucket == nil {
			bucket = &limiterBucket{}
			l.buckets[key] = bucket
		}
		bucket.pending++
		admitted = append(admitted, bucket)
	}
	l.mu.Unlock()

	released := false
	return func(success bool) {
		if released {
			return
		}
		released = true
		l.mu.Lock()
		defer l.mu.Unlock()
		now := l.now()
		for i, bucket := range admitted {
			bucket.pending--
			l.prune(bucket, now)
			if !success {
				bucket.failures = append(bucket.failures, now)
			}
			if bucket.pending == 0 && len(bucket.failures) == 0 {
				delete(l.buckets, keys[i])
			}
		}
	}, nil
}

// BucketCount is diagnostics for tests.
func (l *LoginLimiter) BucketCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}

// CanonicalIP mirrors login_security._ip: trim, reject scoped addresses, map
// IPv4-mapped IPv6 to IPv4 and return ipaddress's canonical string form.
func CanonicalIP(value string) (string, error) {
	if strings.Contains(value, "%") {
		return "", fmt.Errorf("Scoped addresses are not accepted")
	}
	text := strings.TrimSpace(value)
	ip := net.ParseIP(text)
	if ip == nil {
		return "", fmt.Errorf("invalid IP address: %q", value)
	}
	if v4 := ip.To4(); v4 != nil {
		// ipaddress.ip_address("::ffff:1.2.3.4") is IPv6Address with ipv4_mapped,
		// which _ip converts to the plain IPv4 string.
		return v4.String(), nil
	}
	return ip.String(), nil
}

func firstHeaderValues(header http.Header, name string) []string {
	// net/http canonicalises header names; Values returns every line in order.
	return header.Values(name)
}

func forwardedForIP(values []string, trusted map[string]bool) string {
	parsed := []string{}
	for _, line := range values {
		for _, part := range strings.Split(line, ",") {
			parsed = append(parsed, strings.TrimSpace(part))
		}
	}
	for i := len(parsed) - 1; i >= 0; i-- {
		address, err := CanonicalIP(parsed[i])
		if err != nil {
			return ""
		}
		if !trusted[address] {
			return address
		}
	}
	return ""
}

// LoginContextOf mirrors login_security.login_context: socket peer is the
// client unless that exact peer is a configured trusted proxy; forwarded
// headers from any other peer are ignored (proxy_headers=False equivalent).
func LoginContextOf(r *http.Request, trusted map[string]bool) (string, bool) {
	peer := "unknown"
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		peer = host
	} else if r.RemoteAddr != "" {
		peer = r.RemoteAddr
	}
	if canonical, err := CanonicalIP(peer); err == nil {
		peer = canonical
	}
	secure := r.TLS != nil || r.URL.Scheme == "https"
	clientIP := peer
	if trusted != nil && trusted[peer] {
		realIP := firstHeaderValues(r.Header, "X-Real-IP")
		if len(realIP) == 1 {
			if canonical, err := CanonicalIP(realIP[0]); err == nil {
				clientIP = canonical
			}
		} else if len(realIP) == 0 {
			if forwarded := forwardedForIP(firstHeaderValues(r.Header, "X-Forwarded-For"), trusted); forwarded != "" {
				clientIP = forwarded
			}
		}
		proto := firstHeaderValues(r.Header, "X-Forwarded-Proto")
		if len(proto) == 1 && strings.ToLower(strings.TrimSpace(proto[0])) == "https" {
			secure = true
		}
	}
	return clientIP, secure
}

// OriginAllowed mirrors login_security.origin_allowed across TLS default ports.
func OriginAllowed(origin, host string) bool {
	if origin == "" {
		return true
	}
	source, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if (source.Scheme != "http" && source.Scheme != "https") || source.Hostname() == "" ||
		source.User != nil {
		return false
	}
	target, err := url.Parse("//" + host)
	if err != nil {
		return false
	}
	if target.Hostname() == "" || target.User != nil {
		return false
	}
	if !strings.EqualFold(source.Hostname(), target.Hostname()) {
		return false
	}
	sourcePort := source.Port()
	if sourcePort == "" {
		if source.Scheme == "https" {
			sourcePort = "443"
		} else {
			sourcePort = "80"
		}
	}
	targetPort := target.Port()
	if targetPort != "" {
		return sourcePort == targetPort
	}
	defaultPort := "80"
	if source.Scheme == "https" {
		defaultPort = "443"
	}
	return sourcePort == defaultPort
}

// cookieFromRequest reads one cookie value (first occurrence) like Starlette.
func cookieFromRequest(r *http.Request, name string) string {
	if c, err := r.Cookie(name); err == nil {
		return c.Value
	}
	return ""
}

// requestSessionToken mirrors auth.session_token_for.
func (s *Server) requestSessionToken(r *http.Request) string {
	_, secure := LoginContextOf(r, s.trustedProxies)
	cookies := map[string]string{}
	for _, c := range r.Cookies() {
		if _, exists := cookies[c.Name]; !exists {
			cookies[c.Name] = c.Value
		}
	}
	return SessionToken(cookies, secure)
}

// AuthenticateToken mirrors auth.authenticate. It returns the public user
// snapshot {username, role} or an HTTPError (401 with the Python detail text).
func (s *Server) AuthenticateToken(token string) (*User, *HTTPError) {
	if token == "" {
		return nil, ErrHTTP(http.StatusUnauthorized, "未登录")
	}
	record, ok := s.Sessions.Lookup(token)
	if !ok {
		return nil, ErrHTTP(http.StatusUnauthorized, "登录已过期")
	}
	var user *User
	if s.Users != nil {
		user, _ = s.Users.FindUserByID(record.UserID)
	}
	if user == nil || user.AuthVersion != record.AuthVersion {
		s.Sessions.Remove(token)
		return nil, ErrHTTP(http.StatusUnauthorized, "登录已失效，请重新登录")
	}
	if user.Role == "" {
		user.Role = "operator"
	}
	return user, nil
}

// CurrentUser authenticates the request's scheme-preferred session cookie.
func (s *Server) CurrentUser(r *http.Request) (*User, *HTTPError) {
	if s.Users == nil {
		return nil, ErrHTTP(http.StatusUnauthorized, "未登录")
	}
	return s.AuthenticateToken(s.requestSessionToken(r))
}

// RequireAdmin mirrors auth.require_admin.
func (s *Server) RequireAdmin(r *http.Request) (*User, *HTTPError) {
	user, authErr := s.CurrentUser(r)
	if authErr != nil {
		return nil, authErr
	}
	if user.Role != "admin" {
		return nil, ErrHTTP(http.StatusForbidden, "需要管理员权限")
	}
	return user, nil
}

// RequireOperator mirrors auth.require_operator (admin or operator).
func (s *Server) RequireOperator(r *http.Request) (*User, *HTTPError) {
	user, authErr := s.CurrentUser(r)
	if authErr != nil {
		return nil, authErr
	}
	if user.Role != "admin" && user.Role != "operator" {
		return nil, ErrHTTP(http.StatusForbidden, "需要管理员或操作员权限")
	}
	return user, nil
}

func formatHTTPDate(t time.Time) string {
	return t.UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT")
}

// setCookieHeader reproduces Starlette Response.set_cookie output ordering
// (attributes sorted alphabetically: expires, httponly, max-age, path, samesite, secure).
func setCookieHeader(name, value string, maxAge int, secure, httpOnly bool, sameSite string, expiry time.Time) string {
	parts := []string{name + "=" + value}
	if !expiry.IsZero() {
		parts = append(parts, "expires="+formatHTTPDate(expiry))
	}
	if httpOnly {
		parts = append(parts, "HttpOnly")
	}
	if maxAge >= 0 {
		parts = append(parts, "Max-Age="+strconv.Itoa(maxAge))
	}
	parts = append(parts, "Path=/")
	if sameSite != "" {
		parts = append(parts, "SameSite="+sameSite)
	}
	if secure {
		parts = append(parts, "Secure")
	}
	return strings.Join(parts, "; ")
}

// LoginHandler implements POST /api/auth/login.
func (s *Server) LoginHandler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		WriteHTTPError(w, ErrHTTP(http.StatusUnprocessableEntity, "请求内容格式无效"))
		return
	}
	if body.Username == "" || len(body.Username) > 64 {
		WriteHTTPError(w, ErrHTTP(http.StatusUnprocessableEntity, "用户名长度必须为 1-64 个字符"))
		return
	}
	if body.Password == "" || len(body.Password) > 256 {
		WriteHTTPError(w, ErrHTTP(http.StatusUnprocessableEntity, "密码长度必须为 1-256 个字符"))
		return
	}
	clientIP, secure := LoginContextOf(r, s.trustedProxies)
	release, limitErr := s.Limiter.Attempt(clientIP, body.Username)
	if limitErr != nil {
		WriteHTTPError(w, limitErr)
		return
	}
	var user *User
	if s.Users != nil {
		user, _ = s.Users.FindUser(body.Username)
	}
	if user == nil || !VerifyPassword(body.Password, user.Password) {
		release(false)
		WriteHTTPError(w, ErrHTTP(http.StatusUnauthorized, "用户名或密码错误"))
		return
	}
	release(true)
	token := s.Sessions.Create(*user)
	role := user.Role
	if role == "" {
		role = "operator"
	}
	header := setCookieHeader(SessionCookieName(secure), token, SessionTTLSeconds, secure, true, "lax", time.Time{})
	w.Header().Add("Set-Cookie", header)
	WriteJSON(w, http.StatusOK, NewOrderedMap().Set("username", user.Username).Set("role", role))
}

// LogoutHandler implements POST /api/auth/logout: revoke every presented
// session cookie and clear both historical names.
func (s *Server) LogoutHandler(w http.ResponseWriter, r *http.Request) {
	for _, name := range SESSION_COOKIES {
		if token := cookieFromRequest(r, name); token != "" {
			s.Sessions.Remove(token)
		}
	}
	now := s.nowTime()
	w.Header().Add("Set-Cookie", setCookieHeader(SESSION_COOKIE, `""`, 0, true, true, "lax", now))
	w.Header().Add("Set-Cookie", setCookieHeader(HTTP_SESSION_COOKIE, `""`, 0, false, true, "lax", now))
	WriteJSON(w, http.StatusOK, NewOrderedMap().Set("ok", true))
}

// MeHandler implements GET /api/auth/me.
func (s *Server) MeHandler(w http.ResponseWriter, r *http.Request) {
	user, authErr := s.CurrentUser(r)
	if authErr != nil {
		WriteHTTPError(w, authErr)
		return
	}
	role := user.Role
	if role == "" {
		role = "operator"
	}
	WriteJSON(w, http.StatusOK, NewOrderedMap().Set("username", user.Username).Set("role", role))
}

// UsersListHandler implements GET /api/users.
func (s *Server) UsersListHandler(w http.ResponseWriter, r *http.Request) {
	if _, authErr := s.RequireAdmin(r); authErr != nil {
		WriteHTTPError(w, authErr)
		return
	}
	// File-backed stores expose the exact storage.list_users projection (file
	// key order, empty values kept). Memory stores fall back to the struct view.
	if public, ok := s.Users.(interface{ ListUsersPublic() []*OrderedMap }); ok {
		items := make([]any, 0)
		for _, item := range public.ListUsersPublic() {
			items = append(items, item)
		}
		WriteJSON(w, http.StatusOK, items)
		return
	}
	items := []any{}
	if s.Users != nil {
		for _, u := range s.Users.ListUsers() {
			item := NewOrderedMap().Set("username", u.Username)
			role := u.Role
			if role == "" {
				role = "operator"
			}
			item.Set("role", role)
			if u.CreatedAt != "" {
				item.Set("created_at", u.CreatedAt)
			}
			if u.DisplayName != "" {
				item.Set("display_name", u.DisplayName)
			}
			if u.AvatarID != "" {
				item.Set("avatar_id", u.AvatarID)
			}
			items = append(items, item)
		}
	}
	WriteJSON(w, http.StatusOK, items)
}

// decodeJSONBody decodes a JSON request body preserving nothing (handlers map
// to typed structs); whitespace and unknown fields follow pydantic defaults.
func decodeJSONBody(r *http.Request, dst any) error {
	if r.Body == nil {
		return fmt.Errorf("missing body")
	}
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		return err
	}
	return nil
}
