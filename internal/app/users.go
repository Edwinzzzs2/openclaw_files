package app

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	roleAdmin            = "admin"
	roleUser             = "user"
	builtInAdminUsername = "admin"
	usersFileName        = "users.json"
	pbkdf2Iterations     = 100000
	minPasswordLength    = 4
)

type authPrincipal struct {
	Username           string
	Role               string
	RootPath           string
	CanControlOpenClaw bool
	TokenProviders     []string
	BuiltIn            bool
	FromToken          bool
}

func (p authPrincipal) isAdmin() bool {
	return p.Role == roleAdmin
}

func (p authPrincipal) canManageOpenClaw() bool {
	return p.isAdmin() || p.CanControlOpenClaw
}

type userRecord struct {
	Username           string    `json:"username"`
	Role               string    `json:"role"`
	RootPath           string    `json:"rootPath"`
	CanControlOpenClaw bool      `json:"canControlOpenClaw,omitempty"`
	TokenProviders     []string  `json:"tokenProviders,omitempty"`
	PasswordHash       string    `json:"passwordHash"`
	Disabled           bool      `json:"disabled,omitempty"`
	CreatedAt          time.Time `json:"createdAt"`
	UpdatedAt          time.Time `json:"updatedAt"`
}

type userView struct {
	Username           string    `json:"username"`
	Role               string    `json:"role"`
	RootPath           string    `json:"rootPath"`
	ServerRootPath     string    `json:"serverRootPath"`
	CanControlOpenClaw bool      `json:"canControlOpenClaw,omitempty"`
	TokenProviders     []string  `json:"tokenProviders,omitempty"`
	Disabled           bool      `json:"disabled,omitempty"`
	BuiltIn            bool      `json:"builtIn,omitempty"`
	CreatedAt          time.Time `json:"createdAt,omitempty"`
	UpdatedAt          time.Time `json:"updatedAt,omitempty"`
}

type userStore struct {
	mu       sync.RWMutex
	filePath string
	paths    pathResolver
	users    map[string]userRecord
}

func newUserStore(metadataDirectory string, paths pathResolver) (*userStore, error) {
	store := &userStore{
		filePath: filepath.Join(metadataDirectory, usersFileName),
		paths:    paths,
		users:    make(map[string]userRecord),
	}
	if err := store.load(); err != nil {
		return nil, err
	}
	return store, nil
}

func (u *userStore) load() error {
	data, err := os.ReadFile(u.filePath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read users store: %w", err)
	}
	var records []userRecord
	if err := json.Unmarshal(data, &records); err != nil {
		return fmt.Errorf("decode users store: %w", err)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, record := range records {
		username := normalizeUsername(record.Username)
		if username == "" || username == builtInAdminUsername {
			continue
		}
		record.Username = username
		if record.Role != roleAdmin {
			record.Role = roleUser
		} else {
			record.RootPath = ""
		}
		u.users[username] = record
	}
	return nil
}

func (u *userStore) saveLocked() error {
	records := make([]userRecord, 0, len(u.users))
	for _, record := range u.users {
		records = append(records, record)
	}
	sort.Slice(records, func(i, j int) bool {
		return records[i].Username < records[j].Username
	})
	return writeJSONFileAtomic(u.filePath, records, 0o600)
}

func (u *userStore) hasUsers() bool {
	u.mu.RLock()
	defer u.mu.RUnlock()
	return len(u.users) > 0
}

func (u *userStore) get(username string) (userRecord, bool) {
	u.mu.RLock()
	defer u.mu.RUnlock()
	record, ok := u.users[normalizeUsername(username)]
	return record, ok
}

func (u *userStore) viewForPrincipal(principal authPrincipal) userView {
	return userView{
		Username:           principal.Username,
		Role:               principal.Role,
		RootPath:           principal.RootPath,
		ServerRootPath:     u.paths.serverPath(principal.RootPath),
		CanControlOpenClaw: principal.canManageOpenClaw(),
		TokenProviders:     append([]string(nil), principal.TokenProviders...),
		BuiltIn:            principal.BuiltIn,
	}
}

func (u *userStore) viewForRecord(record userRecord) userView {
	return userView{
		Username:           record.Username,
		Role:               record.Role,
		RootPath:           record.RootPath,
		ServerRootPath:     u.paths.serverPath(record.RootPath),
		CanControlOpenClaw: record.Role == roleAdmin || record.CanControlOpenClaw,
		TokenProviders:     append([]string(nil), record.TokenProviders...),
		Disabled:           record.Disabled,
		CreatedAt:          record.CreatedAt,
		UpdatedAt:          record.UpdatedAt,
	}
}

func (u *userStore) listViews(hasBuiltInAdmin bool) []userView {
	u.mu.RLock()
	defer u.mu.RUnlock()

	views := make([]userView, 0, len(u.users)+1)
	if hasBuiltInAdmin {
		views = append(views, userView{
			Username:           builtInAdminUsername,
			Role:               roleAdmin,
			RootPath:           "",
			ServerRootPath:     u.paths.serverPath(""),
			CanControlOpenClaw: true,
			BuiltIn:            true,
		})
	}
	records := make([]userRecord, 0, len(u.users))
	for _, record := range u.users {
		records = append(records, record)
	}
	sort.Slice(records, func(i, j int) bool {
		return records[i].Username < records[j].Username
	})
	for _, record := range records {
		views = append(views, u.viewForRecord(record))
	}
	return views
}

func (u *userStore) create(rawUsername, password, role, rawRootPath string, canControlOpenClaw bool, tokenProviders []string, disabled bool) (userView, error) {
	username, err := validateUsername(rawUsername)
	if err != nil {
		return userView{}, err
	}
	if username == builtInAdminUsername {
		return userView{}, errors.New("admin 为系统保留用户名")
	}
	if err := validatePassword(password); err != nil {
		return userView{}, err
	}
	role, err = validateRole(role)
	if err != nil {
		return userView{}, err
	}
	rootPath := ""
	cleanedProviders := cleanTokenProviders(tokenProviders)
	if role == roleAdmin {
		canControlOpenClaw = true
		cleanedProviders = nil
	} else {
		rootPath, err = u.paths.ensureSubdirectory(rawRootPath)
		if err != nil {
			return userView{}, err
		}
	}
	passwordHash, err := hashPassword(password)
	if err != nil {
		return userView{}, errors.New("密码加密失败")
	}

	now := time.Now().UTC()
	record := userRecord{
		Username:           username,
		Role:               role,
		RootPath:           rootPath,
		CanControlOpenClaw: canControlOpenClaw,
		TokenProviders:     cleanedProviders,
		PasswordHash:       passwordHash,
		Disabled:           disabled,
		CreatedAt:          now,
		UpdatedAt:          now,
	}

	u.mu.Lock()
	defer u.mu.Unlock()
	if _, exists := u.users[username]; exists {
		return userView{}, errUserExists
	}
	u.users[username] = record
	if err := u.saveLocked(); err != nil {
		delete(u.users, username)
		return userView{}, errors.New("无法保存用户配置")
	}
	return u.viewForRecord(record), nil
}

func (u *userStore) update(rawUsername, password, role, rawRootPath string, canControlOpenClaw bool, tokenProviders []string, disabled bool) (userView, error) {
	username := normalizeUsername(rawUsername)
	if username == builtInAdminUsername {
		return userView{}, errors.New("系统内置管理员不支持在此修改")
	}
	role, err := validateRole(role)
	if err != nil {
		return userView{}, err
	}
	if password != "" {
		if err := validatePassword(password); err != nil {
			return userView{}, err
		}
	}
	rootPath := ""
	cleanedProviders := cleanTokenProviders(tokenProviders)
	if role == roleAdmin {
		canControlOpenClaw = true
		cleanedProviders = nil
	} else {
		rootPath, err = u.paths.ensureSubdirectory(rawRootPath)
		if err != nil {
			return userView{}, err
		}
	}

	u.mu.Lock()
	defer u.mu.Unlock()
	existing, exists := u.users[username]
	if !exists {
		return userView{}, errUserNotFound
	}
	updated := existing
	updated.Role = role
	updated.RootPath = rootPath
	updated.CanControlOpenClaw = canControlOpenClaw
	updated.TokenProviders = cleanedProviders
	updated.Disabled = disabled
	updated.UpdatedAt = time.Now().UTC()
	if password != "" {
		passwordHash, err := hashPassword(password)
		if err != nil {
			return userView{}, errors.New("密码加密失败")
		}
		updated.PasswordHash = passwordHash
	}
	u.users[username] = updated
	if err := u.saveLocked(); err != nil {
		u.users[username] = existing
		return userView{}, errors.New("无法保存用户配置")
	}
	return u.viewForRecord(updated), nil
}

func (u *userStore) delete(rawUsername string) error {
	username := normalizeUsername(rawUsername)
	if username == builtInAdminUsername {
		return errors.New("不能删除系统内置管理员")
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	existing, exists := u.users[username]
	if !exists {
		return errUserNotFound
	}
	delete(u.users, username)
	if err := u.saveLocked(); err != nil {
		u.users[username] = existing
		return errors.New("无法保存用户配置")
	}
	return nil
}

var (
	errUserExists   = errors.New("用户名已存在")
	errUserNotFound = errors.New("用户不存在")
)

func normalizeUsername(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

func validateUsername(raw string) (string, error) {
	username := normalizeUsername(raw)
	if username == "" {
		return "", errors.New("用户名不能为空")
	}
	if len(username) > 64 {
		return "", errors.New("用户名不能超过 64 个字符")
	}
	for _, ch := range username {
		if (ch >= 'a' && ch <= 'z') ||
			(ch >= '0' && ch <= '9') ||
			ch == '_' || ch == '-' || ch == '.' {
			continue
		}
		return "", errors.New("用户名仅支持字母、数字、下划线、连字符和点")
	}
	return username, nil
}

func validatePassword(password string) error {
	if len(password) < minPasswordLength {
		return fmt.Errorf("密码长度至少为 %d 位", minPasswordLength)
	}
	if len(password) > 256 {
		return errors.New("密码长度不能超过 256 位")
	}
	return nil
}

func validateRole(role string) (string, error) {
	switch strings.TrimSpace(role) {
	case roleAdmin:
		return roleAdmin, nil
	case "", roleUser:
		return roleUser, nil
	default:
		return "", errors.New("无效的用户角色")
	}
}

func hashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	derived := pbkdf2SHA256([]byte(password), salt, pbkdf2Iterations, 32)
	return fmt.Sprintf(
		"pbkdf2-sha256$%d$%s$%s",
		pbkdf2Iterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(derived),
	), nil
}

func verifyPassword(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	iterations, err := strconv.Atoi(parts[1])
	if err != nil || iterations < 10000 || iterations > 1000000 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) == 0 {
		return false
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(expected) == 0 {
		return false
	}
	actual := pbkdf2SHA256([]byte(password), salt, iterations, len(expected))
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

func pbkdf2SHA256(password, salt []byte, iterations, keyLen int) []byte {
	hashLen := sha256.Size
	numBlocks := (keyLen + hashLen - 1) / hashLen
	derived := make([]byte, 0, numBlocks*hashLen)
	var blockIndex [4]byte
	for block := 1; block <= numBlocks; block++ {
		binary.BigEndian.PutUint32(blockIndex[:], uint32(block))
		mac := hmac.New(sha256.New, password)
		_, _ = mac.Write(salt)
		_, _ = mac.Write(blockIndex[:])
		u := mac.Sum(nil)
		t := append([]byte(nil), u...)
		for iter := 1; iter < iterations; iter++ {
			mac.Reset()
			_, _ = mac.Write(u)
			u = mac.Sum(u[:0])
			for i := range t {
				t[i] ^= u[i]
			}
		}
		derived = append(derived, t...)
	}
	return derived[:keyLen]
}

func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) (authPrincipal, bool) {
	principal, ok := principalFromRequest(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, errors.New("请先登录"))
		return authPrincipal{}, false
	}
	if !principal.isAdmin() {
		writeError(w, http.StatusForbidden, errors.New("仅管理员可执行此操作"))
		return authPrincipal{}, false
	}
	return principal, true
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	users := s.users.listViews(s.config.Password != "")
	writeJSON(w, http.StatusOK, map[string]any{"users": users})
}

func cleanTokenProviders(providers []string) []string {
	if len(providers) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(providers))
	cleaned := make([]string, 0, len(providers))
	for _, raw := range providers {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		cleaned = append(cleaned, name)
	}
	if len(cleaned) == 0 {
		return nil
	}
	return cleaned
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var request struct {
		Username           string   `json:"username"`
		Password           string   `json:"password"`
		Role               string   `json:"role"`
		RootPath           string   `json:"rootPath"`
		CanControlOpenClaw bool     `json:"canControlOpenClaw"`
		TokenProviders     []string `json:"tokenProviders"`
		Disabled           bool     `json:"disabled"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("创建用户请求格式错误"))
		return
	}
	user, err := s.users.create(
		request.Username,
		request.Password,
		request.Role,
		request.RootPath,
		request.CanControlOpenClaw,
		request.TokenProviders,
		request.Disabled,
	)
	if err != nil {
		switch {
		case errors.Is(err, errUserExists):
			writeError(w, http.StatusConflict, err)
		default:
			writeError(w, http.StatusBadRequest, err)
		}
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"user": user})
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	targetUsername := normalizeUsername(r.PathValue("username"))
	var request struct {
		Password           string   `json:"password"`
		Role               string   `json:"role"`
		RootPath           string   `json:"rootPath"`
		CanControlOpenClaw bool     `json:"canControlOpenClaw"`
		TokenProviders     []string `json:"tokenProviders"`
		Disabled           bool     `json:"disabled"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("更新用户请求格式错误"))
		return
	}
	if targetUsername == principal.Username && (request.Disabled || request.Role != roleAdmin) {
		writeError(w, http.StatusBadRequest, errors.New("不能禁用当前登录的管理员或取消自己的管理员权限"))
		return
	}
	user, err := s.users.update(
		targetUsername,
		request.Password,
		request.Role,
		request.RootPath,
		request.CanControlOpenClaw,
		request.TokenProviders,
		request.Disabled,
	)
	if err != nil {
		switch {
		case errors.Is(err, errUserNotFound):
			writeError(w, http.StatusNotFound, err)
		default:
			writeError(w, http.StatusBadRequest, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": user})
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	targetUsername := normalizeUsername(r.PathValue("username"))
	if targetUsername == principal.Username {
		writeError(w, http.StatusBadRequest, errors.New("不能删除当前登录账号"))
		return
	}
	if err := s.users.delete(targetUsername); err != nil {
		switch {
		case errors.Is(err, errUserNotFound):
			writeError(w, http.StatusNotFound, err)
		default:
			writeError(w, http.StatusBadRequest, err)
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
