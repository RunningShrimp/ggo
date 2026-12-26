package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
)

// ---- RuoYi 响应形状（WithResponseEnvelope(false)：直接序列化 handler 返回值）----

// R 是 RuoYi AjaxResult 等价物：{code, msg}。
type R struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
}

func rc() *R { return &R{Code: 200, Msg: "操作成功"} }

// TokenR 是登录响应：{code, msg, token}。
type TokenR struct {
	Code  int    `json:"code"`
	Msg   string `json:"msg"`
	Token string `json:"token"`
}

// TableR 是 RuoYi TableDataInfo：{code, msg, total, rows}（分页列表）。
type TableR[T any] struct {
	Code  int    `json:"code"`
	Msg   string `json:"msg"`
	Total int64  `json:"total"`
	Rows  []T    `json:"rows"`
}

func tableR[T any](total int64, rows []T) *TableR[T] {
	return &TableR[T]{Code: 200, Msg: "查询成功", Total: total, Rows: rows}
}

func rowsOrEmpty[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return v
}

// ---- 错误（经 ErrorMapper 映射为结构化 HTTP 错误；比 RuoYi 的 HTTP200+code:500 更正确）----

var (
	errBadCredentials = errors.New("ruoyi: 用户不存在/密码错误")
	errUserDisabled   = errors.New("ruoyi: 用户已停用")
	errUserNotFound   = errors.New("ruoyi: 用户不存在")
	errRoleNotFound   = errors.New("ruoyi: 角色不存在")
	errConfigNotFound = errors.New("ruoyi: 参数不存在")
	errDictNotFound   = errors.New("ruoyi: 字典不存在")
	errDeptNotFound   = errors.New("ruoyi: 部门不存在")
	errMenuNotFound   = errors.New("ruoyi: 菜单不存在")
	errAdminProtected = errors.New("ruoyi: 不允许操作超级管理员用户")
)

// errorMapper 把业务哨兵错误映射为 contract.Error（HTTP 状态码 + 错误码）。
func errorMapper(err error) *contract.Error {
	switch {
	case errors.Is(err, errBadCredentials), errors.Is(err, errUserDisabled):
		return contract.NewError(contract.KindUnauthenticated, "", err.Error())
	case errors.Is(err, errUserNotFound), errors.Is(err, errRoleNotFound),
		errors.Is(err, errConfigNotFound), errors.Is(err, errDictNotFound),
		errors.Is(err, errDeptNotFound), errors.Is(err, errMenuNotFound),
		errors.Is(err, errNoticeNotFound), errors.Is(err, errDictDataNotFound):
		return contract.NewError(contract.KindNotFound, "", err.Error())
	case errors.Is(err, errPostAssigned):
		return contract.NewError(contract.KindInvalidArgument, "", err.Error())
	case errors.Is(err, errAdminProtected):
		return contract.NewError(contract.KindForbidden, "", err.Error())
	case errors.Is(err, sql.ErrNoRows):
		return contract.NewError(contract.KindNotFound, "", "记录不存在")
	}
	return nil // 交给 httpx 兜底
}

// ---- 认证模块：登录 / 用户信息 / 登出 ----

// LoginReq 登录请求（RuoYi：userName/password/code/uuid）。
type LoginReq struct {
	UserName string `json:"username" validate:"required,min=2,max=20"`
	Password string `json:"password" validate:"required,min=5,max=20"`
}

// LoginResp 登录响应（RuoYi {code,msg,token}）。
type LoginResp struct {
	Code  int    `json:"code"`
	Msg   string `json:"msg"`
	Token string `json:"token"`
}

// SysUser 是 sys_user 的 API 视图（字段名对齐 RuoYi 前端）。
type SysUser struct {
	UserID      int64   `json:"userId"`
	DeptID      int64   `json:"deptId"`
	UserName    string  `json:"userName"`
	NickName    string  `json:"nickName"`
	Email       string  `json:"email"`
	Phonenumber string  `json:"phonenumber"`
	Sex         string  `json:"sex"`
	Status      string  `json:"status"`
	CreateTime  int64   `json:"createTime"`
	Remark      string  `json:"remark"`
	Roles       []RoleR `json:"roles,omitempty"`
	RoleIDs     []int64 `json:"roleIds,omitempty"`
}

// GetInfoResp 是 /getInfo 响应（RuoYi：user + roles + permissions）。
type GetInfoResp struct {
	Code     int      `json:"code"`
	Msg      string   `json:"msg"`
	User     *SysUser `json:"user"`
	RoleKeys []string `json:"roles"`
	Perms    []string `json:"permissions"`
}

// AuthService 承载登录态签发与用户信息查询。
type AuthService struct {
	db       *sql.DB
	secret   []byte
	issuer   string
	audience string
	ttl      time.Duration
	loginLog LoginLogEnqueuer // 可选：登录成功/失败异步落 sys_logininfor（nil 则不记录）
}

// AuthOption 是 NewAuthService 的函数式选项。
type AuthOption func(*AuthService) error

// WithAuthDB 注入数据库连接池。
func WithAuthDB(db *sql.DB) AuthOption {
	return func(s *AuthService) error {
		if db == nil {
			return fmt.Errorf("ruoyi: nil auth db")
		}
		s.db = db
		return nil
	}
}

// WithSecret 设置 HS256 签名密钥。
func WithSecret(secret []byte) AuthOption {
	return func(s *AuthService) error {
		if len(secret) < 32 {
			return fmt.Errorf("ruoyi: jwt secret must be >= 32 bytes")
		}
		s.secret = secret
		return nil
	}
}

// WithIssuer 设置 JWT iss。
func WithIssuer(issuer string) AuthOption {
	return func(s *AuthService) error { s.issuer = issuer; return nil }
}

// WithAudience 设置 JWT aud。
func WithAudience(audience string) AuthOption {
	return func(s *AuthService) error { s.audience = audience; return nil }
}

// WithTTL 设置 token 有效期（<=0 回退 30m）。
func WithTTL(ttl time.Duration) AuthOption {
	return func(s *AuthService) error { s.ttl = ttl; return nil }
}

// WithLoginLog 注入登录日志队列（登录成功/失败都会异步写一条 sys_logininfor）。
func WithLoginLog(q LoginLogEnqueuer) AuthOption {
	return func(s *AuthService) error { s.loginLog = q; return nil }
}

// NewAuthService 构造期校验签名材料（>=32 字节，fail-closed HS256 门槛）。
func NewAuthService(opts ...AuthOption) (*AuthService, error) {
	s := &AuthService{}
	for _, opt := range opts {
		if opt != nil {
			if err := opt(s); err != nil {
				return nil, err
			}
		}
	}
	if len(s.secret) < 32 {
		return nil, fmt.Errorf("ruoyi: jwt secret must be >= 32 bytes")
	}
	if s.ttl <= 0 {
		s.ttl = 30 * time.Minute
	}
	return s, nil
}

// LoadUser 查用户与角色（登录用，按登录名）。
func (s *AuthService) LoadUser(ctx context.Context, userName string) (*SysUser, []string, []int64, []string, error) {
	var (
		u                SysUser
		password, status string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT user_id, dept_id, user_name, nick_name, email, phonenumber, sex, status, password, remark
		 FROM sys_user WHERE user_name = ? AND del_flag = '0'`, userName).
		Scan(&u.UserID, &u.DeptID, &u.UserName, &u.NickName, &u.Email, &u.Phonenumber, &u.Sex, &status, &password, &u.Remark)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil, nil, errBadCredentials
	}
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("ruoyi: query user: %w", err)
	}
	if status != "0" {
		return nil, nil, nil, nil, errUserDisabled
	}
	return loadDetail(s, ctx, &u)
}

// LoadUserByID 查用户与角色（getInfo 用，按 JWT sub 里的 user_id）。
func (s *AuthService) LoadUserByID(ctx context.Context, userID int64) (*SysUser, []string, []int64, []string, error) {
	var (
		u                SysUser
		password, status string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT user_id, dept_id, user_name, nick_name, email, phonenumber, sex, status, password, remark
		 FROM sys_user WHERE user_id = ? AND del_flag = '0'`, userID).
		Scan(&u.UserID, &u.DeptID, &u.UserName, &u.NickName, &u.Email, &u.Phonenumber, &u.Sex, &status, &password, &u.Remark)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil, nil, errUserNotFound
	}
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("ruoyi: query user: %w", err)
	}
	if status != "0" {
		return nil, nil, nil, nil, errUserDisabled
	}
	return loadDetail(s, ctx, &u)
}

// loadDetail 补齐角色的 role_key/role_id 与权限串。
func loadDetail(s *AuthService, ctx context.Context, u *SysUser) (*SysUser, []string, []int64, []string, error) {
	roleKeys, roleIDs := []string{}, []int64{}
	rrows, err := s.db.QueryContext(ctx,
		`SELECT r.role_id, r.role_key FROM sys_role r
		 JOIN sys_user_role ur ON ur.role_id = r.role_id
		 WHERE ur.user_id = ? AND r.status = '0' AND r.del_flag = '0' ORDER BY r.role_sort`, u.UserID)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("ruoyi: query roles: %w", err)
	}
	defer rrows.Close()
	for rrows.Next() {
		var id int64
		var key string
		if err := rrows.Scan(&id, &key); err != nil {
			return nil, nil, nil, nil, fmt.Errorf("ruoyi: scan role: %w", err)
		}
		roleIDs, roleKeys = append(roleIDs, id), append(roleKeys, key)
	}
	if err := rrows.Err(); err != nil {
		return nil, nil, nil, nil, fmt.Errorf("ruoyi: roles iter: %w", err)
	}

	perms, err := s.loadPerms(ctx, u.UserID)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	return u, roleKeys, roleIDs, perms, nil
}

// loadPerms 汇总用户角色可见的权限串；admin 角色展开为全部权限（RuoYi 的超级管理员语义）。
func (s *AuthService) loadPerms(ctx context.Context, userID int64) ([]string, error) {
	isAdmin, err := queryInt64(s.db,
		`SELECT COUNT(1) FROM sys_user_role ur JOIN sys_role r ON r.role_id = ur.role_id
		 WHERE ur.user_id = ? AND r.role_key = 'admin'`, userID)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: check admin: %w", err)
	}
	q := `SELECT DISTINCT m.perms FROM sys_menu m
	      JOIN sys_role_menu rm ON rm.menu_id = m.menu_id
	      JOIN sys_user_role ur ON ur.role_id = rm.role_id
	      WHERE ur.user_id = ? AND m.perms <> '' AND m.status = '0'`
	if isAdmin > 0 {
		q = `SELECT DISTINCT perms FROM sys_menu WHERE perms <> '' AND status = '0'`
	}
	rows, err := s.db.QueryContext(ctx, q, userID)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: query perms: %w", err)
	}
	defer rows.Close()
	perms := []string{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("ruoyi: scan perm: %w", err)
		}
		perms = append(perms, p)
	}
	return perms, rows.Err()
}

// login 端点：校验 bcrypt 密码，签发 HS256 JWT，落登录轨迹。
// 成功/失败都会异步写一条 sys_logininfor（注入 WithLoginLog 时），写入失败不影响本端点。
func (s *AuthService) login(ctx context.Context, req LoginReq) (LoginResp, error) {
	resp, err := s.doLogin(ctx, &req)
	s.recordLoginLog(ctx, req.UserName, err)
	if err != nil {
		return LoginResp{}, err
	}
	return *resp, nil
}

// recordLoginLog 把一次登录尝试折叠为一条登录日志投递给异步队列。
func (s *AuthService) recordLoginLog(ctx context.Context, name string, err error) {
	if s.loginLog == nil {
		return
	}
	meta := reqMetaFromContext(ctx)
	ip := remoteIP(meta.remoteAddr)
	browser, os := uaInfo(meta.userAgent)
	status, msg := "0", "登录成功"
	if err != nil {
		status, msg = "1", strings.TrimPrefix(err.Error(), "ruoyi: ")
	}
	// 队列任务活得比请求久：解绑 request 取消信号（保留 trace 等值），否则响应返回后 ctx
	// 已取消、Enqueue 会静默丢任务。
	s.loginLog.EnqueueLoginLog(context.WithoutCancel(ctx), LoginLogR{
		UserName:      name,
		IPAddr:        ip,
		LoginLocation: loginLocation(ip),
		Browser:       browser,
		OS:            os,
		Status:        status,
		Msg:           msg,
		LoginTime:     nowSeconds(),
	})
}

// doLogin 原登录主链路（凭据校验 → 签发 → 落用户登录痕迹）。
func (s *AuthService) doLogin(ctx context.Context, req *LoginReq) (*LoginResp, error) {
	u, roleKeys, _, perms, err := s.LoadUser(ctx, req.UserName)
	if err != nil {
		return nil, err
	}
	var passwordHash string
	if err := s.db.QueryRowContext(ctx,
		`SELECT password FROM sys_user WHERE user_id = ?`, u.UserID).Scan(&passwordHash); err != nil {
		return nil, fmt.Errorf("ruoyi: load password: %w", err)
	}
	if bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(req.Password)) != nil {
		return nil, errBadCredentials
	}

	now := time.Now()
	token, err := s.signToken(u.UserID, u.UserName, roleKeys, perms, now)
	if err != nil {
		return nil, err
	}
	meta := reqMetaFromContext(ctx)
	if _, err := s.db.ExecContext(ctx,
		`UPDATE sys_user SET login_ip = ?, login_date = ? WHERE user_id = ?`,
		strings.Split(meta.remoteAddr, ":")[0], now.Unix(), u.UserID); err != nil {
		return nil, fmt.Errorf("ruoyi: update login trace: %w", err)
	}
	return &LoginResp{Code: 200, Msg: "操作成功", Token: token}, nil
}

// signToken 生成 HS256 JWT（header/claims/payload 全 base64url，RFC 7519）。
func (s *AuthService) signToken(userID int64, userName string, roleKeys, perms []string, now time.Time) (string, error) {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{
		"sub":   fmt.Sprintf("%d", userID),
		"uname": userName,
		"roles": roleKeys,
		"perms": perms,
		"iss":   s.issuer,
		"aud":   s.audience,
		"iat":   now.Unix(),
		"exp":   now.Add(s.ttl).Unix(),
	})
	if err != nil {
		return "", fmt.Errorf("ruoyi: encode claims: %w", err)
	}
	payload := base64.RawURLEncoding.EncodeToString(claims)
	signingInput := header + "." + payload
	mac := hmac.New(sha256.New, s.secret)
	mac.Write([]byte(signingInput))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return signingInput + "." + sig, nil
}

// getInfo 端点：当前主体信息（Principal 由本地 HS256 校验器注入）。
func (s *AuthService) getInfo(ctx context.Context, _ httpx.Empty) (GetInfoResp, error) {
	p, _ := contract.PrincipalFromContext(ctx)
	userID, perr := strconv.ParseInt(p.Subject, 10, 64)
	if perr != nil {
		return GetInfoResp{}, fmt.Errorf("ruoyi: bad subject %q: %w", p.Subject, errUserNotFound)
	}
	u, roleKeys, roleIDs, perms, err := s.LoadUserByID(ctx, userID)
	if err != nil {
		return GetInfoResp{}, err
	}
	u.Roles = make([]RoleR, 0, len(roleKeys))
	for _, k := range roleKeys {
		u.Roles = append(u.Roles, RoleR{RoleKey: k})
	}
	u.RoleIDs = roleIDs
	return GetInfoResp{Code: 200, Msg: "操作成功", User: u, RoleKeys: roleKeys, Perms: perms}, nil
}

// logout 端点：无状态 JWT 由客户端丢弃；服务端仅返回成功。
func (s *AuthService) logout(_ context.Context, _ httpx.Empty) (R, error) { return *rc(), nil }

// hs256Verifier is a local HS256 JWT verifier implementing contract.AuthVerifier
// until contrib/auth/oidc lands in T2.3. Enforces >=32B secret, mandatory exp > 0,
// and constant-time HMAC-SHA256 verification.
type hs256Verifier struct {
	secret           []byte
	issuer, audience string
}

func (v *hs256Verifier) Verify(_ context.Context, r *http.Request) (contract.Principal, error) {
	unauth := func(msg string) (contract.Principal, error) {
		return contract.Principal{}, contract.NewError(contract.KindUnauthenticated, "UNAUTHENTICATED", msg)
	}
	scheme, tok, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || tok == "" {
		return unauth("missing bearer token")
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return unauth("malformed token")
	}
	strictB64 := base64.RawURLEncoding.Strict()
	hdrBytes, err := strictB64.DecodeString(parts[0])
	if err != nil {
		return unauth("invalid token header")
	}
	var hdr struct {
		Alg string `json:"alg"`
	}
	if json.Unmarshal(hdrBytes, &hdr) != nil || hdr.Alg != "HS256" {
		return unauth("unsupported algorithm")
	}
	sig, err := strictB64.DecodeString(parts[2])
	if err != nil {
		return unauth("invalid signature")
	}
	mac := hmac.New(sha256.New, v.secret)
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if subtle.ConstantTimeCompare(sig, mac.Sum(nil)) != 1 {
		return unauth("signature mismatch")
	}
	raw, err := strictB64.DecodeString(parts[1])
	if err != nil {
		return unauth("invalid claims")
	}
	var claims map[string]any
	if json.Unmarshal(raw, &claims) != nil {
		return unauth("invalid claims")
	}
	const maxSafeInt = float64(1 << 53)
	expF, expOK := claims["exp"].(float64)
	now := time.Now().Unix()
	if !expOK || math.IsNaN(expF) || math.IsInf(expF, 0) || expF <= 0 || expF >= maxSafeInt || now >= int64(expF) {
		return unauth("token expired")
	}
	if nbfRaw, exists := claims["nbf"]; exists {
		nbfF, nbfOK := nbfRaw.(float64)
		if !nbfOK || math.IsNaN(nbfF) || math.IsInf(nbfF, 0) || nbfF < 0 || nbfF >= maxSafeInt || now < int64(nbfF) {
			return unauth("token not yet valid")
		}
	}
	if iss, _ := claims["iss"].(string); v.issuer != "" && iss != v.issuer {
		return unauth("invalid issuer")
	}
	if aud, _ := claims["aud"].(string); v.audience != "" && aud != v.audience {
		return unauth("invalid audience")
	}
	sub, _ := claims["sub"].(string)
	if sub == "" {
		return unauth("missing sub")
	}
	p := contract.Principal{Subject: sub, Roles: toSlice(claims["roles"]), Perms: toSet(claims["perms"]), Claims: claims}
	return p, nil
}

func toSlice(v any) []string {
	list, _ := v.([]any)
	if len(list) == 0 {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, it := range list {
		if s, ok := it.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func toSet(v any) map[string]struct{} {
	list, _ := v.([]any)
	if len(list) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(list))
	for _, it := range list {
		if s, ok := it.(string); ok && s != "" {
			out[s] = struct{}{}
		}
	}
	return out
}

// newJWTVerifier 构造本地 HS256 校验器（>=32 字节密钥，强制 exp > 0）。
func (s *AuthService) newJWTVerifier() (contract.AuthVerifier, error) {
	if len(s.secret) < 32 {
		return nil, errors.New("ruoyi: jwt secret must be >= 32 bytes")
	}
	return &hs256Verifier{secret: s.secret, issuer: s.issuer, audience: s.audience}, nil
}

// userName 取当前主体名。
func userName(ctx context.Context) string {
	p, _ := contract.PrincipalFromContext(ctx)
	return p.Subject
}
