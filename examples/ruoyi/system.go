package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/RunningShrimp/ggo/core"
)

// ---- 视图类型（字段名对齐 RuoYi 前端）----

type RoleR struct {
	RoleID     int64  `json:"roleId"`
	RoleName   string `json:"roleName"`
	RoleKey    string `json:"roleKey"`
	RoleSort   int64  `json:"roleSort"`
	DataScope  string `json:"dataScope"`
	Status     string `json:"status"`
	Remark     string `json:"remark"`
	CreateTime int64  `json:"createTime"`
}

type MenuR struct {
	MenuID     int64  `json:"menuId"`
	MenuName   string `json:"menuName"`
	ParentID   int64  `json:"parentId"`
	OrderNum   int64  `json:"orderNum"`
	Path       string `json:"path"`
	Component  string `json:"component"`
	MenuType   string `json:"menuType"`
	Visible    string `json:"visible"`
	Status     string `json:"status"`
	Perms      string `json:"perms"`
	Icon       string `json:"icon"`
	CreateTime int64  `json:"createTime"`
}

type DeptR struct {
	DeptID     int64    `json:"deptId"`
	ParentID   int64    `json:"parentId"`
	Ancestors  string   `json:"ancestors"`
	DeptName   string   `json:"deptName"`
	OrderNum   int64    `json:"orderNum"`
	Leader     string   `json:"leader"`
	Status     string   `json:"status"`
	CreateTime int64    `json:"createTime"`
	Children   []*DeptR `json:"children,omitempty"`
}

type DictTypeR struct {
	DictID     int64  `json:"dictId"`
	DictName   string `json:"dictName"`
	DictType   string `json:"dictType"`
	Status     string `json:"status"`
	Remark     string `json:"remark"`
	CreateTime int64  `json:"createTime"`
}

type DictDataR struct {
	DictCode   int64  `json:"dictCode"`
	DictSort   int64  `json:"dictSort"`
	DictLabel  string `json:"dictLabel"`
	DictValue  string `json:"dictValue"`
	DictType   string `json:"dictType"`
	ListClass  string `json:"listClass"`
	IsDefault  string `json:"isDefault"`
	Status     string `json:"status"`
	CreateTime int64  `json:"createTime"`
}

type ConfigR struct {
	ConfigID    int64  `json:"configId"`
	ConfigName  string `json:"configName"`
	ConfigKey   string `json:"configKey"`
	ConfigValue string `json:"configValue"`
	ConfigType  string `json:"configType"`
	Remark      string `json:"remark"`
	CreateTime  int64  `json:"createTime"`
}

type OperLogR struct {
	OperID        int64  `json:"operId"`
	Title         string `json:"title"`
	BusinessType  int64  `json:"businessType"`
	Method        string `json:"method"`
	RequestMethod string `json:"requestMethod"`
	OperName      string `json:"operName"`
	OperURL       string `json:"operUrl"`
	OperIP        string `json:"operIp"`
	Status        int64  `json:"status"`
	OperTime      int64  `json:"operTime"`
}

// PostR 是 sys_post 的 API 视图（岗位管理页 + 用户编辑页岗位下拉）。
type PostR struct {
	PostID     int64  `json:"postId"`
	PostCode   string `json:"postCode"`
	PostName   string `json:"postName"`
	PostSort   int64  `json:"postSort"`
	Status     string `json:"status"`
	Remark     string `json:"remark"`
	CreateTime int64  `json:"createTime"`
}

// TreeNode 是前端树控件节点形状（el-tree-select / Treeselect：id/label/children）。
type TreeNode struct {
	ID       int64       `json:"id"`
	Label    string      `json:"label"`
	Children []*TreeNode `json:"children,omitempty"`
}

// NoticeR 是 sys_notice 的 API 视图；createTime 用若依 Java 端序列化的
// "yyyy-MM-dd HH:mm:ss" 字符串（前端公告预览直接展示原文，不做 parseTime）。
type NoticeR struct {
	NoticeID      int64  `json:"noticeId"`
	NoticeTitle   string `json:"noticeTitle"`
	NoticeType    string `json:"noticeType"`
	NoticeContent string `json:"noticeContent,omitempty"`
	Status        string `json:"status"`
	CreateBy      string `json:"createBy"`
	CreateTime    string `json:"createTime"`
	Remark        string `json:"remark,omitempty"`
}

func noticeTime(unix int64) string { return time.Unix(unix, 0).Format("2006-01-02 15:04:05") }

// DataR 是带 data 字段的响应（RuoYi 单实体 GET 与下拉数据形状：{code,msg,data}）。
type DataR[T any] struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data T      `json:"data"`
}

// dataR 构造 code=200 的带数据响应。
func dataR[T any](data T) *DataR[T] { return &DataR[T]{Code: 200, Msg: "操作成功", Data: data} }

// ---- Store：全部系统模块的仓储与端点 ----

// Store 聚合 db 连接与异步日志队列。
type Store struct {
	db   *sql.DB
	logs LogEnqueuer
}

// LogEnqueuer 由 main 注入（kit/jobs Worker 或同步实现）。
type LogEnqueuer interface {
	EnqueueOperLog(ctx context.Context, e OperLogR)
}

// StoreOption 是 NewStore 的函数式选项（GGO008）。
type StoreOption func(*Store)

// WithDB 注入数据库连接池。
func WithDB(db *sql.DB) StoreOption { return func(s *Store) { s.db = db } }

// WithLogs 注入操作日志队列。
func WithLogs(logs LogEnqueuer) StoreOption { return func(s *Store) { s.logs = logs } }

// NewStore 构造期校验持有连接。
func NewStore(opts ...StoreOption) (*Store, error) {
	s := &Store{}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	if s.db == nil {
		return nil, fmt.Errorf("ruoyi: nil db")
	}
	return s, nil
}

// pageReq 分页参数（RuoYi：pageNum/pageSize）。
type pageReq struct {
	PageNum  int64 `json:"-" bind:"query:pageNum,default=1" validate:"min=1,max=100000"`
	PageSize int64 `json:"-" bind:"query:pageSize,default=10" validate:"min=1,max=100"`
}

func (p pageReq) offset() int64 { return (p.PageNum - 1) * p.PageSize }

func clause(filter, like string, args *[]any) string {
	if filter == "" || like == "" {
		return ""
	}
	*args = append(*args, "%"+like+"%")
	return " AND " + filter + " LIKE ?"
}

func clauseEq(filter, val string, args *[]any) string {
	if val == "" {
		return ""
	}
	*args = append(*args, val)
	return " AND " + filter + " = ?"
}

// ---- 用户管理 ----

type UserListReq struct {
	pageReq
	UserName    string `json:"-" bind:"query:userName"`
	Phonenumber string `json:"-" bind:"query:phonenumber"`
	Status      string `json:"-" bind:"query:status"`
	DeptID      int64  `json:"-" bind:"query:deptId"`
}

func (s *Store) listUsers(c *core.Context, req *UserListReq) (*TableR[SysUser], error) {
	args := []any{}
	where := " WHERE del_flag = '0'" +
		clause("user_name", req.UserName, &args) +
		clause("phonenumber", req.Phonenumber, &args) +
		clauseEq("status", req.Status, &args)
	if req.DeptID > 0 {
		where += " AND dept_id IN (SELECT dept_id FROM sys_dept WHERE dept_id = ? OR ancestors LIKE ?)"
		args = append(args, req.DeptID, fmt.Sprintf("%%,%d", req.DeptID))
	}
	var total int64
	if err := s.db.QueryRowContext(c.Context(), "SELECT COUNT(1) FROM sys_user"+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("ruoyi: count users: %w", err)
	}
	args = append(args, req.PageSize, req.offset())
	rows, err := s.db.QueryContext(c.Context(),
		`SELECT user_id, dept_id, user_name, nick_name, email, phonenumber, sex, status, create_time, remark
		 FROM sys_user`+where+` ORDER BY user_id LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list users: %w", err)
	}
	defer rows.Close()
	list := []SysUser{}
	for rows.Next() {
		var u SysUser
		if err := rows.Scan(&u.UserID, &u.DeptID, &u.UserName, &u.NickName, &u.Email, &u.Phonenumber, &u.Sex, &u.Status, &u.CreateTime, &u.Remark); err != nil {
			return nil, fmt.Errorf("ruoyi: scan user: %w", err)
		}
		list = append(list, u)
	}
	return tableR(total, rowsOrEmpty(list)), rows.Err()
}

type UserBody struct {
	UserID      int64   `json:"userId"`
	DeptID      int64   `json:"deptId"`
	UserName    string  `json:"userName"`
	NickName    string  `json:"nickName" validate:"required"`
	Password    string  `json:"password"`
	Status      string  `json:"status"`
	Email       string  `json:"email"`
	Phonenumber string  `json:"phonenumber"`
	Sex         string  `json:"sex"`
	Remark      string  `json:"remark"`
	RoleIDs     []int64 `json:"roleIds"`
}

type UserGetReq struct {
	UserID int64 `bind:"path:userId" validate:"required,min=1"`
}

type UserAddReq struct {
	UserID      int64   `json:"-"`
	DeptID      int64   `json:"deptId"`
	UserName    string  `json:"userName" validate:"required,min=2,max=30"`
	NickName    string  `json:"nickName" validate:"required,min=1,max=30"`
	Password    string  `json:"password" validate:"min=5,max=20"`
	Status      string  `json:"status"`
	Email       string  `json:"email"`
	Phonenumber string  `json:"phonenumber"`
	Sex         string  `json:"sex"`
	Remark      string  `json:"remark"`
	RoleIDs     []int64 `json:"roleIds"`
}

func (s *Store) addUser(c *core.Context, req *UserAddReq) (*R, error) {
	if slices.Contains(req.RoleIDs, 1) && !isSuperAdmin(c) {
		return nil, errAdminProtected
	}
	var exists int64
	if err := s.db.QueryRowContext(c.Context(),
		`SELECT COUNT(1) FROM sys_user WHERE user_name = ?`, req.UserName).Scan(&exists); err != nil {
		return nil, fmt.Errorf("ruoyi: check username: %w", err)
	}
	if exists > 0 {
		return &R{}, core.NewError(core.KindConflict, "", "新增用户'"+req.UserName+"'失败，登录账号已存在")
	}
	pwd := req.Password
	if pwd == "" {
		if err := s.db.QueryRowContext(c.Context(),
			`SELECT config_value FROM sys_config WHERE config_key = 'sys.user.initPassword'`).Scan(&pwd); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("ruoyi: init password: %w", err)
		}
		if pwd == "" {
			pwd = "123456"
		}
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pwd), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: hash password: %w", err)
	}

	tx, err := s.db.BeginTx(c.Context(), nil)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(c.Context(),
		`INSERT INTO sys_user (dept_id, user_name, nick_name, email, phonenumber, sex, password, status, create_by, create_time, remark)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		req.DeptID, req.UserName, req.NickName, req.Email, req.Phonenumber, req.Sex, string(hash), req.Status,
		userName(c), nowSeconds(), req.Remark)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: insert user: %w", err)
	}
	uid, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("ruoyi: last insert id: %w", err)
	}
	for _, rid := range req.RoleIDs {
		if _, err := tx.ExecContext(c.Context(), `INSERT OR IGNORE INTO sys_user_role (user_id, role_id) VALUES (?, ?)`, uid, rid); err != nil {
			return nil, fmt.Errorf("ruoyi: link role: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("ruoyi: commit user: %w", err)
	}
	return rc(), nil
}

// UserGetResp GET /system/user/{userId} 响应：data + posts/roles 全量 + postIds/roleIds
// （前端用户新增/编辑对话框依赖这四组数据；新增对话框走 /system/user/ 的 UserBlankResp）。
type UserGetResp struct {
	Code    int      `json:"code"`
	Msg     string   `json:"msg"`
	Data    *SysUser `json:"data"`
	Posts   []PostR  `json:"posts"`
	Roles   []RoleR  `json:"roles"`
	PostIDs []int64  `json:"postIds"`
	RoleIDs []int64  `json:"roleIds"`
}

func (s *Store) getUser(c *core.Context, req *UserGetReq) (*UserGetResp, error) {
	var u SysUser
	err := s.db.QueryRowContext(c.Context(),
		`SELECT user_id, dept_id, user_name, nick_name, email, phonenumber, sex, status, create_time, remark
		 FROM sys_user WHERE user_id = ? AND del_flag = '0'`, req.UserID).
		Scan(&u.UserID, &u.DeptID, &u.UserName, &u.NickName, &u.Email, &u.Phonenumber, &u.Sex, &u.Status, &u.CreateTime, &u.Remark)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errUserNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("ruoyi: get user: %w", err)
	}
	posts, err := s.listAllPosts(c.Context())
	if err != nil {
		return nil, err
	}
	roles, err := s.listAllRoles(c.Context())
	if err != nil {
		return nil, err
	}
	roleIDs, err := s.userRoleIDs(c.Context(), req.UserID)
	if err != nil {
		return nil, err
	}
	postIDs, err := s.userPostIDs(c.Context(), req.UserID)
	if err != nil {
		return nil, err
	}
	u.RoleIDs = roleIDs
	return &UserGetResp{Code: 200, Msg: "操作成功", Data: &u, Posts: posts, Roles: roles, PostIDs: postIDs, RoleIDs: roleIDs}, nil
}

func (s *Store) editUser(c *core.Context, req *UserBody) (*R, error) {
	if req.UserID == 1 || (slices.Contains(req.RoleIDs, 1) && !isSuperAdmin(c)) {
		return &R{}, errAdminProtected
	}
	tx, err := s.db.BeginTx(c.Context(), nil)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(c.Context(),
		`UPDATE sys_user SET dept_id = ?, nick_name = ?, email = ?, phonenumber = ?, sex = ?, status = ?, update_by = ?, update_time = ?, remark = ?
		 WHERE user_id = ? AND del_flag = '0'`,
		req.DeptID, req.NickName, req.Email, req.Phonenumber, req.Sex, req.Status,
		userName(c), nowSeconds(), req.Remark, req.UserID)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: update user: %w", err)
	}
	if _, err := tx.ExecContext(c.Context(), `DELETE FROM sys_user_role WHERE user_id = ?`, req.UserID); err != nil {
		return nil, fmt.Errorf("ruoyi: clear roles: %w", err)
	}
	for _, rid := range req.RoleIDs {
		if _, err := tx.ExecContext(c.Context(), `INSERT OR IGNORE INTO sys_user_role (user_id, role_id) VALUES (?, ?)`, req.UserID, rid); err != nil {
			return nil, fmt.Errorf("ruoyi: link role: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("ruoyi: commit user edit: %w", err)
	}
	return rc(), nil
}

type UserDelReq struct {
	// 逗号分隔的 ID 列表（与若依一致：DELETE /system/user/{userId} 传 "1,2,3"）。
	UserIDs string `bind:"path:userId" validate:"required"`
}

func (s *Store) delUser(c *core.Context, req *UserDelReq) (*R, error) {
	ids, err := parseIntList(req.UserIDs)
	if err != nil {
		return nil, core.NewError(core.KindInvalidArgument, "", "删除用户参数错误，ID 列表格式应为 '1,2,3'")
	}
	for _, id := range ids {
		if id == 1 {
			return &R{}, errAdminProtected
		}
	}
	for _, id := range ids {
		if _, err := s.db.ExecContext(c.Context(),
			`UPDATE sys_user SET del_flag = '2', update_by = ?, update_time = ? WHERE user_id = ?`,
			userName(c), nowSeconds(), id); err != nil {
			return nil, fmt.Errorf("ruoyi: delete user: %w", err)
		}
	}
	return rc(), nil
}

// ---- 角色管理 ----

type RoleListReq struct {
	pageReq
	RoleName string `json:"-" bind:"query:roleName"`
	RoleKey  string `json:"-" bind:"query:roleKey"`
	Status   string `json:"-" bind:"query:status"`
}

func (s *Store) listRoles(c *core.Context, req *RoleListReq) (*TableR[RoleR], error) {
	args := []any{}
	where := " WHERE del_flag = '0'" +
		clause("role_name", req.RoleName, &args) +
		clause("role_key", req.RoleKey, &args) +
		clauseEq("status", req.Status, &args)
	var total int64
	if err := s.db.QueryRowContext(c.Context(), "SELECT COUNT(1) FROM sys_role"+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("ruoyi: count roles: %w", err)
	}
	args = append(args, req.PageSize, req.offset())
	rows, err := s.db.QueryContext(c.Context(),
		`SELECT role_id, role_name, role_key, role_sort, data_scope, status, remark, create_time
		 FROM sys_role`+where+` ORDER BY role_sort LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list roles: %w", err)
	}
	defer rows.Close()
	list := []RoleR{}
	for rows.Next() {
		var r RoleR
		if err := rows.Scan(&r.RoleID, &r.RoleName, &r.RoleKey, &r.RoleSort, &r.DataScope, &r.Status, &r.Remark, &r.CreateTime); err != nil {
			return nil, fmt.Errorf("ruoyi: scan role: %w", err)
		}
		list = append(list, r)
	}
	return tableR(total, rowsOrEmpty(list)), rows.Err()
}

type RoleBody struct {
	RoleID    int64   `json:"roleId"`
	RoleName  string  `json:"roleName" validate:"required,min=1,max=30"`
	RoleKey   string  `json:"roleKey" validate:"required,min=1,max=100"`
	RoleSort  int64   `json:"roleSort" validate:"required,min=0"`
	DataScope string  `json:"dataScope"`
	Status    string  `json:"status"`
	Remark    string  `json:"remark"`
	MenuIDs   []int64 `json:"menuIds"`
}

func (s *Store) addRole(c *core.Context, req *RoleBody) (*R, error) {
	var exists int64
	if err := s.db.QueryRowContext(c.Context(), `SELECT COUNT(1) FROM sys_role WHERE role_key = ?`, req.RoleKey).Scan(&exists); err != nil {
		return nil, fmt.Errorf("ruoyi: check role key: %w", err)
	}
	if exists > 0 {
		return &R{}, core.NewError(core.KindConflict, "", "新增角色'"+req.RoleName+"'失败，角色权限已存在")
	}
	tx, err := s.db.BeginTx(c.Context(), nil)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(c.Context(),
		`INSERT INTO sys_role (role_name, role_key, role_sort, data_scope, status, create_by, create_time, remark)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		req.RoleName, req.RoleKey, req.RoleSort, defaultDataScope(req.DataScope), req.Status, userName(c), nowSeconds(), req.Remark)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: insert role: %w", err)
	}
	rid, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("ruoyi: last insert id: %w", err)
	}
	for _, mid := range req.MenuIDs {
		if _, err := tx.ExecContext(c.Context(), `INSERT OR IGNORE INTO sys_role_menu (role_id, menu_id) VALUES (?, ?)`, rid, mid); err != nil {
			return nil, fmt.Errorf("ruoyi: link menu: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("ruoyi: commit role: %w", err)
	}
	return rc(), nil
}

type RoleGetReq struct {
	RoleID int64 `bind:"path:roleId" validate:"required,min=1"`
}

func (s *Store) getRole(c *core.Context, req *RoleGetReq) (*RoleR, error) {
	var r RoleR
	err := s.db.QueryRowContext(c.Context(),
		`SELECT role_id, role_name, role_key, role_sort, data_scope, status, remark, create_time
		 FROM sys_role WHERE role_id = ? AND del_flag = '0'`, req.RoleID).
		Scan(&r.RoleID, &r.RoleName, &r.RoleKey, &r.RoleSort, &r.DataScope, &r.Status, &r.Remark, &r.CreateTime)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errRoleNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("ruoyi: get role: %w", err)
	}
	return &r, nil
}

func (s *Store) editRole(c *core.Context, req *RoleBody) (*R, error) {
	if req.RoleID == 1 && !isSuperAdmin(c) {
		return &R{}, errAdminProtected
	}
	tx, err := s.db.BeginTx(c.Context(), nil)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(c.Context(),
		`UPDATE sys_role SET role_name = ?, role_key = ?, role_sort = ?, data_scope = ?, status = ?, update_by = ?, update_time = ?, remark = ?
		 WHERE role_id = ? AND del_flag = '0'`,
		req.RoleName, req.RoleKey, req.RoleSort, defaultDataScope(req.DataScope), req.Status, userName(c), nowSeconds(), req.Remark, req.RoleID); err != nil {
		return nil, fmt.Errorf("ruoyi: update role: %w", err)
	}
	if _, err := tx.ExecContext(c.Context(), `DELETE FROM sys_role_menu WHERE role_id = ?`, req.RoleID); err != nil {
		return nil, fmt.Errorf("ruoyi: clear menus: %w", err)
	}
	for _, mid := range req.MenuIDs {
		if _, err := tx.ExecContext(c.Context(), `INSERT OR IGNORE INTO sys_role_menu (role_id, menu_id) VALUES (?, ?)`, req.RoleID, mid); err != nil {
			return nil, fmt.Errorf("ruoyi: link menu: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("ruoyi: commit role edit: %w", err)
	}
	return rc(), nil
}

type RoleDelReq struct {
	// 逗号分隔的 ID 列表（与若依一致：DELETE /system/role/{roleId} 传 "1,2,3"）。
	RoleIDs string `bind:"path:roleId" validate:"required"`
}

func (s *Store) delRole(c *core.Context, req *RoleDelReq) (*R, error) {
	ids, err := parseIntList(req.RoleIDs)
	if err != nil {
		return nil, core.NewError(core.KindInvalidArgument, "", "删除角色参数错误，ID 列表格式应为 '1,2,3'")
	}
	for _, id := range ids {
		if id == 1 {
			return &R{}, core.NewError(core.KindForbidden, "", "不允许操作内置管理员角色")
		}
	}
	for _, id := range ids {
		if _, err := s.db.ExecContext(c.Context(),
			`UPDATE sys_role SET del_flag = '2', update_by = ?, update_time = ? WHERE role_id = ?`,
			userName(c), nowSeconds(), id); err != nil {
			return nil, fmt.Errorf("ruoyi: delete role: %w", err)
		}
	}
	return rc(), nil
}

// parseIntList 解析若依风格的逗号分隔 ID 列表（"1,2,3"），空项/非法项报错。
func parseIntList(s string) ([]int64, error) {
	parts := strings.Split(s, ",")
	ids := make([]int64, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		id, perr := strconv.ParseInt(p, 10, 64)
		if perr != nil {
			return nil, fmt.Errorf("ruoyi: invalid id %q in %q", p, s)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// ---- 菜单管理 ----

type MenuListReq struct {
	MenuName string `json:"-" bind:"query:menuName"`
	Status   string `json:"-" bind:"query:status"`
}

func (s *Store) listMenus(c *core.Context, req *MenuListReq) (*DataR[[]MenuR], error) {
	args := []any{}
	where := " WHERE 1=1" + clause("menu_name", req.MenuName, &args) + clauseEq("status", req.Status, &args)
	rows, err := s.db.QueryContext(c.Context(),
		`SELECT menu_id, menu_name, parent_id, order_num, path, component, menu_type, visible, status, perms, icon, create_time
		 FROM sys_menu`+where+` ORDER BY parent_id, order_num`, args...)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list menus: %w", err)
	}
	defer rows.Close()
	list := []MenuR{}
	for rows.Next() {
		var m MenuR
		if err := rows.Scan(&m.MenuID, &m.MenuName, &m.ParentID, &m.OrderNum, &m.Path, &m.Component, &m.MenuType, &m.Visible, &m.Status, &m.Perms, &m.Icon, &m.CreateTime); err != nil {
			return nil, fmt.Errorf("ruoyi: scan menu: %w", err)
		}
		list = append(list, m)
	}
	// RuoYi v3.9.2 前端 menu/index.vue 期望 res.data = 扁平数组，由前端 handleTree("menuId") 组树。
	return dataR(rowsOrEmpty(list)), rows.Err()
}

type MenuBody struct {
	MenuID    int64  `json:"menuId"`
	MenuName  string `json:"menuName" validate:"required,min=1,max=50"`
	ParentID  int64  `json:"parentId"`
	OrderNum  int64  `json:"orderNum"`
	Path      string `json:"path"`
	Component string `json:"component"`
	MenuType  string `json:"menuType" validate:"required,oneof=M|C|F"`
	Visible   string `json:"visible"`
	Status    string `json:"status"`
	Perms     string `json:"perms"`
	Icon      string `json:"icon"`
}

func (s *Store) addMenu(c *core.Context, req *MenuBody) (*R, error) {
	if _, err := s.db.ExecContext(c.Context(),
		`INSERT INTO sys_menu (menu_name, parent_id, order_num, path, component, menu_type, visible, status, perms, icon, create_by, create_time)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		req.MenuName, req.ParentID, req.OrderNum, req.Path, req.Component, req.MenuType, req.Visible, req.Status,
		req.Perms, req.Icon, userName(c), nowSeconds()); err != nil {
		return nil, fmt.Errorf("ruoyi: insert menu: %w", err)
	}
	return rc(), nil
}

type MenuGetReq struct {
	MenuID int64 `bind:"path:menuId" validate:"required,min=1"`
}

func (s *Store) getMenu(c *core.Context, req *MenuGetReq) (*MenuR, error) {
	var m MenuR
	err := s.db.QueryRowContext(c.Context(),
		`SELECT menu_id, menu_name, parent_id, order_num, path, component, menu_type, visible, status, perms, icon, create_time
		 FROM sys_menu WHERE menu_id = ?`, req.MenuID).
		Scan(&m.MenuID, &m.MenuName, &m.ParentID, &m.OrderNum, &m.Path, &m.Component, &m.MenuType, &m.Visible, &m.Status, &m.Perms, &m.Icon, &m.CreateTime)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errMenuNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("ruoyi: get menu: %w", err)
	}
	return &m, nil
}

func (s *Store) editMenu(c *core.Context, req *MenuBody) (*R, error) {
	if req.MenuID == req.ParentID {
		return &R{}, core.NewError(core.KindInvalidArgument, "", "修改菜单失败，上级菜单不能选择自己")
	}
	if _, err := s.db.ExecContext(c.Context(),
		`UPDATE sys_menu SET menu_name = ?, parent_id = ?, order_num = ?, path = ?, component = ?, menu_type = ?, visible = ?, status = ?, perms = ?, icon = ?, update_by = ?, update_time = ?
		 WHERE menu_id = ?`,
		req.MenuName, req.ParentID, req.OrderNum, req.Path, req.Component, req.MenuType, req.Visible, req.Status,
		req.Perms, req.Icon, userName(c), nowSeconds(), req.MenuID); err != nil {
		return nil, fmt.Errorf("ruoyi: update menu: %w", err)
	}
	return rc(), nil
}

func (s *Store) delMenu(c *core.Context, req *MenuGetReq) (*R, error) {
	var children int64
	if err := s.db.QueryRowContext(c.Context(), `SELECT COUNT(1) FROM sys_menu WHERE parent_id = ?`, req.MenuID).Scan(&children); err != nil {
		return nil, fmt.Errorf("ruoyi: count children: %w", err)
	}
	if children > 0 {
		return &R{}, core.NewError(core.KindConflict, "", "存在子菜单,不允许删除")
	}
	if _, err := s.db.ExecContext(c.Context(), `DELETE FROM sys_menu WHERE menu_id = ?`, req.MenuID); err != nil {
		return nil, fmt.Errorf("ruoyi: delete menu: %w", err)
	}
	return rc(), nil
}

// ---- 部门管理 ----

type DeptListReq struct {
	DeptName string `json:"-" bind:"query:deptName"`
	Status   string `json:"-" bind:"query:status"`
}

func (s *Store) listDepts(c *core.Context, req *DeptListReq) (*DataR[[]DeptR], error) {
	args := []any{}
	where := " WHERE del_flag = '0'" + clause("dept_name", req.DeptName, &args) + clauseEq("status", req.Status, &args)
	rows, err := s.db.QueryContext(c.Context(),
		`SELECT dept_id, parent_id, ancestors, dept_name, order_num, leader, status, create_time
		 FROM sys_dept`+where+` ORDER BY parent_id, order_num`, args...)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list depts: %w", err)
	}
	defer rows.Close()
	list := []DeptR{}
	for rows.Next() {
		var d DeptR
		if err := rows.Scan(&d.DeptID, &d.ParentID, &d.Ancestors, &d.DeptName, &d.OrderNum, &d.Leader, &d.Status, &d.CreateTime); err != nil {
			return nil, fmt.Errorf("ruoyi: scan dept: %w", err)
		}
		list = append(list, d)
	}
	// RuoYi v3.9.2 前端 dept/index.vue 期望 res.data = 扁平数组，由前端 handleTree("deptId") 组树。
	return dataR(rowsOrEmpty(list)), rows.Err()
}

// defaultDataScope 缺省数据范围为 1（全部数据权限）。
func defaultDataScope(scope string) string {
	if scope == "" {
		return "1"
	}
	return scope
}

type DeptBody struct {
	DeptID   int64  `json:"deptId"`
	ParentID int64  `json:"parentId"`
	DeptName string `json:"deptName" validate:"required,min=1,max=30"`
	OrderNum int64  `json:"orderNum"`
	Leader   string `json:"leader"`
	Status   string `json:"status"`
}

func (s *Store) addDept(c *core.Context, req *DeptBody) (*R, error) {
	var ancestors string
	if req.ParentID > 0 {
		if err := s.db.QueryRowContext(c.Context(), `SELECT ancestors FROM sys_dept WHERE dept_id = ?`, req.ParentID).Scan(&ancestors); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return &R{}, errDeptNotFound
			}
			return nil, fmt.Errorf("ruoyi: parent ancestors: %w", err)
		}
		ancestors = ancestors + "," + fmt.Sprintf("%d", req.ParentID)
	} else {
		ancestors = "0"
	}
	if _, err := s.db.ExecContext(c.Context(),
		`INSERT INTO sys_dept (parent_id, ancestors, dept_name, order_num, leader, status, create_by, create_time)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		req.ParentID, ancestors, req.DeptName, req.OrderNum, req.Leader, req.Status, userName(c), nowSeconds()); err != nil {
		return nil, fmt.Errorf("ruoyi: insert dept: %w", err)
	}
	return rc(), nil
}

type DeptGetReq struct {
	DeptID int64 `bind:"path:deptId" validate:"required,min=1"`
}

func (s *Store) getDept(c *core.Context, req *DeptGetReq) (*DeptR, error) {
	var d DeptR
	err := s.db.QueryRowContext(c.Context(),
		`SELECT dept_id, parent_id, ancestors, dept_name, order_num, leader, status, create_time
		 FROM sys_dept WHERE dept_id = ? AND del_flag = '0'`, req.DeptID).
		Scan(&d.DeptID, &d.ParentID, &d.Ancestors, &d.DeptName, &d.OrderNum, &d.Leader, &d.Status, &d.CreateTime)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errDeptNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("ruoyi: get dept: %w", err)
	}
	return &d, nil
}

func (s *Store) editDept(c *core.Context, req *DeptBody) (*R, error) {
	if req.DeptID == req.ParentID {
		return &R{}, core.NewError(core.KindInvalidArgument, "", "修改部门失败，上级部门不能是自己")
	}
	if _, err := s.db.ExecContext(c.Context(),
		`UPDATE sys_dept SET parent_id = ?, dept_name = ?, order_num = ?, leader = ?, status = ?, update_by = ?, update_time = ?
		 WHERE dept_id = ? AND del_flag = '0'`,
		req.ParentID, req.DeptName, req.OrderNum, req.Leader, req.Status, userName(c), nowSeconds(), req.DeptID); err != nil {
		return nil, fmt.Errorf("ruoyi: update dept: %w", err)
	}
	return rc(), nil
}

func (s *Store) delDept(c *core.Context, req *DeptGetReq) (*R, error) {
	var children int64
	if err := s.db.QueryRowContext(c.Context(), `SELECT COUNT(1) FROM sys_dept WHERE parent_id = ? AND del_flag = '0'`, req.DeptID).Scan(&children); err != nil {
		return nil, fmt.Errorf("ruoyi: count depts: %w", err)
	}
	if children > 0 {
		return &R{}, core.NewError(core.KindConflict, "", "存在下级部门,不允许删除")
	}
	if _, err := s.db.ExecContext(c.Context(), `UPDATE sys_dept SET del_flag = '2' WHERE dept_id = ?`, req.DeptID); err != nil {
		return nil, fmt.Errorf("ruoyi: delete dept: %w", err)
	}
	return rc(), nil
}

// ---- 字典管理 ----

type DictTypeListReq struct {
	pageReq
	DictName string `json:"-" bind:"query:dictName"`
	DictType string `json:"-" bind:"query:dictType"`
	Status   string `json:"-" bind:"query:status"`
}

func (s *Store) listDictTypes(c *core.Context, req *DictTypeListReq) (*TableR[DictTypeR], error) {
	args := []any{}
	where := " WHERE 1=1" + clause("dict_name", req.DictName, &args) + clause("dict_type", req.DictType, &args) + clauseEq("status", req.Status, &args)
	var total int64
	if err := s.db.QueryRowContext(c.Context(), "SELECT COUNT(1) FROM sys_dict_type"+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("ruoyi: count dict types: %w", err)
	}
	args = append(args, req.PageSize, req.offset())
	rows, err := s.db.QueryContext(c.Context(),
		`SELECT dict_id, dict_name, dict_type, status, remark, create_time FROM sys_dict_type`+where+` ORDER BY dict_id LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list dict types: %w", err)
	}
	defer rows.Close()
	list := []DictTypeR{}
	for rows.Next() {
		var d DictTypeR
		if err := rows.Scan(&d.DictID, &d.DictName, &d.DictType, &d.Status, &d.Remark, &d.CreateTime); err != nil {
			return nil, fmt.Errorf("ruoyi: scan dict type: %w", err)
		}
		list = append(list, d)
	}
	return tableR(total, rowsOrEmpty(list)), rows.Err()
}

type DictTypeBody struct {
	DictID   int64  `json:"dictId"`
	DictName string `json:"dictName" validate:"required,min=1,max=100"`
	DictType string `json:"dictType" validate:"required,min=1,max=100"`
	Status   string `json:"status"`
	Remark   string `json:"remark"`
}

func (s *Store) addDictType(c *core.Context, req *DictTypeBody) (*R, error) {
	var exists int64
	if err := s.db.QueryRowContext(c.Context(), `SELECT COUNT(1) FROM sys_dict_type WHERE dict_type = ?`, req.DictType).Scan(&exists); err != nil {
		return nil, fmt.Errorf("ruoyi: check dict type: %w", err)
	}
	if exists > 0 {
		return &R{}, core.NewError(core.KindConflict, "", "新增字典'"+req.DictName+"'失败，字典类型已存在")
	}
	if _, err := s.db.ExecContext(c.Context(),
		`INSERT INTO sys_dict_type (dict_name, dict_type, status, create_by, create_time, remark) VALUES (?, ?, ?, ?, ?, ?)`,
		req.DictName, req.DictType, req.Status, userName(c), nowSeconds(), req.Remark); err != nil {
		return nil, fmt.Errorf("ruoyi: insert dict type: %w", err)
	}
	return rc(), nil
}

type DictTypeGetReq struct {
	DictID int64 `bind:"path:dictId" validate:"required,min=1"`
}

func (s *Store) getDictType(c *core.Context, req *DictTypeGetReq) (*DictTypeR, error) {
	var d DictTypeR
	err := s.db.QueryRowContext(c.Context(),
		`SELECT dict_id, dict_name, dict_type, status, remark, create_time FROM sys_dict_type WHERE dict_id = ?`, req.DictID).
		Scan(&d.DictID, &d.DictName, &d.DictType, &d.Status, &d.Remark, &d.CreateTime)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errDictNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("ruoyi: get dict type: %w", err)
	}
	return &d, nil
}

func (s *Store) editDictType(c *core.Context, req *DictTypeBody) (*R, error) {
	tx, err := s.db.BeginTx(c.Context(), nil)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var oldType string
	if err := tx.QueryRowContext(c.Context(), `SELECT dict_type FROM sys_dict_type WHERE dict_id = ?`, req.DictID).Scan(&oldType); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return &R{}, errDictNotFound
		}
		return nil, fmt.Errorf("ruoyi: load dict type: %w", err)
	}
	if _, err := tx.ExecContext(c.Context(),
		`UPDATE sys_dict_type SET dict_name = ?, dict_type = ?, status = ?, update_by = ?, update_time = ?, remark = ? WHERE dict_id = ?`,
		req.DictName, req.DictType, req.Status, userName(c), nowSeconds(), req.Remark, req.DictID); err != nil {
		return nil, fmt.Errorf("ruoyi: update dict type: %w", err)
	}
	if oldType != req.DictType {
		if _, err := tx.ExecContext(c.Context(), `UPDATE sys_dict_data SET dict_type = ? WHERE dict_type = ?`, req.DictType, oldType); err != nil {
			return nil, fmt.Errorf("ruoyi: cascade dict data: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("ruoyi: commit dict type: %w", err)
	}
	return rc(), nil
}

func (s *Store) delDictType(c *core.Context, req *DictTypeGetReq) (*R, error) {
	tx, err := s.db.BeginTx(c.Context(), nil)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var t string
	if err := tx.QueryRowContext(c.Context(), `SELECT dict_type FROM sys_dict_type WHERE dict_id = ?`, req.DictID).Scan(&t); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return &R{}, errDictNotFound
		}
		return nil, fmt.Errorf("ruoyi: load dict type: %w", err)
	}
	if _, err := tx.ExecContext(c.Context(), `DELETE FROM sys_dict_data WHERE dict_type = ?`, t); err != nil {
		return nil, fmt.Errorf("ruoyi: delete dict data: %w", err)
	}
	if _, err := tx.ExecContext(c.Context(), `DELETE FROM sys_dict_type WHERE dict_id = ?`, req.DictID); err != nil {
		return nil, fmt.Errorf("ruoyi: delete dict type: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("ruoyi: commit dict del: %w", err)
	}
	return rc(), nil
}

type DictDataListReq struct {
	DictType string `json:"-" bind:"path:dictType" validate:"required,min=1"`
}

func (s *Store) listDictData(c *core.Context, req *DictDataListReq) (*DataR[[]DictDataR], error) {
	args := []any{}
	where := " WHERE 1=1" + clauseEq("dict_type", req.DictType, &args)
	rows, err := s.db.QueryContext(c.Context(),
		`SELECT dict_code, dict_sort, dict_label, dict_value, dict_type, list_class, is_default, status, create_time
		 FROM sys_dict_data`+where+` ORDER BY dict_sort`, args...)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list dict data: %w", err)
	}
	defer rows.Close()
	list := []DictDataR{}
	for rows.Next() {
		var d DictDataR
		if err := rows.Scan(&d.DictCode, &d.DictSort, &d.DictLabel, &d.DictValue, &d.DictType, &d.ListClass, &d.IsDefault, &d.Status, &d.CreateTime); err != nil {
			return nil, fmt.Errorf("ruoyi: scan dict data: %w", err)
		}
		list = append(list, d)
	}
	// RuoYi 前端下拉用 res.data 数组（任务要求 {code,msg,data} 形状）。
	return dataR(rowsOrEmpty(list)), rows.Err()
}

// ---- 参数管理 ----

type ConfigListReq struct {
	pageReq
	ConfigName string `json:"-" bind:"query:configName"`
	ConfigKey  string `json:"-" bind:"query:configKey"`
	ConfigType string `json:"-" bind:"query:configType"`
}

func (s *Store) listConfigs(c *core.Context, req *ConfigListReq) (*TableR[ConfigR], error) {
	args := []any{}
	where := " WHERE 1=1" + clause("config_name", req.ConfigName, &args) + clause("config_key", req.ConfigKey, &args) + clauseEq("config_type", req.ConfigType, &args)
	var total int64
	if err := s.db.QueryRowContext(c.Context(), "SELECT COUNT(1) FROM sys_config"+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("ruoyi: count configs: %w", err)
	}
	args = append(args, req.PageSize, req.offset())
	rows, err := s.db.QueryContext(c.Context(),
		`SELECT config_id, config_name, config_key, config_value, config_type, remark, create_time
		 FROM sys_config`+where+` ORDER BY config_id LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list configs: %w", err)
	}
	defer rows.Close()
	list := []ConfigR{}
	for rows.Next() {
		var cf ConfigR
		if err := rows.Scan(&cf.ConfigID, &cf.ConfigName, &cf.ConfigKey, &cf.ConfigValue, &cf.ConfigType, &cf.Remark, &cf.CreateTime); err != nil {
			return nil, fmt.Errorf("ruoyi: scan config: %w", err)
		}
		list = append(list, cf)
	}
	return tableR(total, rowsOrEmpty(list)), rows.Err()
}

type ConfigBody struct {
	ConfigID    int64  `json:"configId"`
	ConfigName  string `json:"configName" validate:"required,min=1,max=100"`
	ConfigKey   string `json:"configKey" validate:"required,min=1,max=100"`
	ConfigValue string `json:"configValue" validate:"required"`
	ConfigType  string `json:"configType"`
	Remark      string `json:"remark"`
}

func (s *Store) addConfig(c *core.Context, req *ConfigBody) (*R, error) {
	var exists int64
	if err := s.db.QueryRowContext(c.Context(), `SELECT COUNT(1) FROM sys_config WHERE config_key = ?`, req.ConfigKey).Scan(&exists); err != nil {
		return nil, fmt.Errorf("ruoyi: check config key: %w", err)
	}
	if exists > 0 {
		return &R{}, core.NewError(core.KindConflict, "", "新增参数'"+req.ConfigName+"'失败，参数键名已存在")
	}
	if _, err := s.db.ExecContext(c.Context(),
		`INSERT INTO sys_config (config_name, config_key, config_value, config_type, create_by, create_time, remark)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		req.ConfigName, req.ConfigKey, req.ConfigValue, req.ConfigType, userName(c), nowSeconds(), req.Remark); err != nil {
		return nil, fmt.Errorf("ruoyi: insert config: %w", err)
	}
	return rc(), nil
}

type ConfigGetReq struct {
	ConfigID int64 `bind:"path:configId" validate:"required,min=1"`
}

func (s *Store) getConfig(c *core.Context, req *ConfigGetReq) (*ConfigR, error) {
	var cf ConfigR
	err := s.db.QueryRowContext(c.Context(),
		`SELECT config_id, config_name, config_key, config_value, config_type, remark, create_time
		 FROM sys_config WHERE config_id = ?`, req.ConfigID).
		Scan(&cf.ConfigID, &cf.ConfigName, &cf.ConfigKey, &cf.ConfigValue, &cf.ConfigType, &cf.Remark, &cf.CreateTime)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errConfigNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("ruoyi: get config: %w", err)
	}
	return &cf, nil
}

// ConfigKeyReq 按 key 取值（RuoYi：/system/config/configKey/{configKey}）。
type ConfigKeyReq struct {
	ConfigKey string `bind:"path:configKey" validate:"required,min=1,max=100"`
}

// ConfigValueResp configKey 查询响应（RuoYi：{code:200,msg,value}，code 为数字）。
type ConfigValueResp struct {
	Code  int    `json:"code"`
	Msg   string `json:"msg"`
	Value string `json:"value"`
}

func (s *Store) getConfigValue(c *core.Context, req *ConfigKeyReq) (*ConfigValueResp, error) {
	var v string
	if err := s.db.QueryRowContext(c.Context(),
		`SELECT config_value FROM sys_config WHERE config_key = ?`, req.ConfigKey).Scan(&v); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errConfigNotFound
		}
		return nil, fmt.Errorf("ruoyi: get config value: %w", err)
	}
	return &ConfigValueResp{Code: 200, Msg: "操作成功", Value: v}, nil
}

func (s *Store) editConfig(c *core.Context, req *ConfigBody) (*R, error) {
	if _, err := s.db.ExecContext(c.Context(),
		`UPDATE sys_config SET config_name = ?, config_key = ?, config_value = ?, config_type = ?, update_by = ?, update_time = ?, remark = ?
		 WHERE config_id = ?`,
		req.ConfigName, req.ConfigKey, req.ConfigValue, req.ConfigType, userName(c), nowSeconds(), req.Remark, req.ConfigID); err != nil {
		return nil, fmt.Errorf("ruoyi: update config: %w", err)
	}
	return rc(), nil
}

func (s *Store) delConfig(c *core.Context, req *ConfigGetReq) (*R, error) {
	if _, err := s.db.ExecContext(c.Context(), `DELETE FROM sys_config WHERE config_id = ?`, req.ConfigID); err != nil {
		return nil, fmt.Errorf("ruoyi: delete config: %w", err)
	}
	return rc(), nil
}

// ---- 操作日志（查询 + 清空；写入走异步队列）----

type OperLogListReq struct {
	pageReq
	Title        string `json:"-" bind:"query:title"`
	OperName     string `json:"-" bind:"query:operName"`
	BusinessType string `json:"-" bind:"query:businessType"`
}

func (s *Store) listOperLogs(c *core.Context, req *OperLogListReq) (*TableR[OperLogR], error) {
	args := []any{}
	where := " WHERE 1=1" +
		clause("title", req.Title, &args) +
		clause("oper_name", req.OperName, &args) +
		clauseEq("business_type", req.BusinessType, &args)
	var total int64
	if err := s.db.QueryRowContext(c.Context(), "SELECT COUNT(1) FROM sys_oper_log"+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("ruoyi: count oper logs: %w", err)
	}
	args = append(args, req.PageSize, req.offset())
	rows, err := s.db.QueryContext(c.Context(),
		`SELECT oper_id, title, business_type, method, request_method, oper_name, oper_url, oper_ip, status, oper_time
		 FROM sys_oper_log`+where+` ORDER BY oper_id DESC LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list oper logs: %w", err)
	}
	defer rows.Close()
	list := []OperLogR{}
	for rows.Next() {
		var l OperLogR
		if err := rows.Scan(&l.OperID, &l.Title, &l.BusinessType, &l.Method, &l.RequestMethod, &l.OperName, &l.OperURL, &l.OperIP, &l.Status, &l.OperTime); err != nil {
			return nil, fmt.Errorf("ruoyi: scan oper log: %w", err)
		}
		list = append(list, l)
	}
	return tableR(total, rowsOrEmpty(list)), rows.Err()
}

func (s *Store) cleanOperLogs(c *core.Context, req *struct{}) (*R, error) {
	if _, err := s.db.ExecContext(c.Context(), `DELETE FROM sys_oper_log`); err != nil {
		return nil, fmt.Errorf("ruoyi: clean oper logs: %w", err)
	}
	return rc(), nil
}

// ---- 模块装配 ----

// module 把全部系统端点注册为一个 core.Module（显式 RequirePerm 鉴权策略）。
func (s *Store) module(auth *AuthService) core.Module {
	return moduleFunc{name: "ruoyi-system", routes: func(r *core.Router) {
		// 认证（公开）
		core.Post(r, "/login", auth.login, core.Public())
		core.Post(r, "/logout", auth.logout, core.RequireAuth())
		core.Get(r, "/getInfo", auth.getInfo, core.RequireAuth())

		// 用户管理
		core.Get(r, "/system/user/list", s.listUsers, core.RequirePerm("system:user:list"))
		core.Get(r, "/system/user/{userId}", s.getUser, core.RequirePerm("system:user:query"))
		core.Post(r, "/system/user", s.addUser, core.RequirePerm("system:user:add"))
		core.Put(r, "/system/user", s.editUser, core.RequirePerm("system:user:edit"))
		core.Delete(r, "/system/user/{userId}", s.delUser, core.RequirePerm("system:user:remove"))

		// 角色管理
		core.Get(r, "/system/role/list", s.listRoles, core.RequirePerm("system:role:list"))
		core.Get(r, "/system/role/{roleId}", s.getRole, core.RequirePerm("system:role:query"))
		core.Post(r, "/system/role", s.addRole, core.RequirePerm("system:role:add"))
		core.Put(r, "/system/role", s.editRole, core.RequirePerm("system:role:edit"))
		core.Delete(r, "/system/role/{roleId}", s.delRole, core.RequirePerm("system:role:remove"))

		// 菜单管理
		core.Get(r, "/system/menu/list", s.listMenus, core.RequirePerm("system:menu:list"))
		core.Get(r, "/system/menu/{menuId}", s.getMenu, core.RequirePerm("system:menu:query"))
		core.Post(r, "/system/menu", s.addMenu, core.RequirePerm("system:menu:add"))
		core.Put(r, "/system/menu", s.editMenu, core.RequirePerm("system:menu:edit"))
		core.Delete(r, "/system/menu/{menuId}", s.delMenu, core.RequirePerm("system:menu:remove"))

		// 部门管理
		core.Get(r, "/system/dept/list", s.listDepts, core.RequirePerm("system:dept:list"))
		core.Get(r, "/system/dept/{deptId}", s.getDept, core.RequirePerm("system:dept:query"))
		core.Post(r, "/system/dept", s.addDept, core.RequirePerm("system:dept:add"))
		core.Put(r, "/system/dept", s.editDept, core.RequirePerm("system:dept:edit"))
		core.Delete(r, "/system/dept/{deptId}", s.delDept, core.RequirePerm("system:dept:remove"))

		// 字典管理
		core.Get(r, "/system/dict/type/list", s.listDictTypes, core.RequirePerm("system:dict:list"))
		core.Get(r, "/system/dict/type/{dictId}", s.getDictType, core.RequirePerm("system:dict:query"))
		core.Post(r, "/system/dict/type", s.addDictType, core.RequirePerm("system:dict:add"))
		core.Put(r, "/system/dict/type", s.editDictType, core.RequirePerm("system:dict:edit"))
		core.Delete(r, "/system/dict/type/{dictId}", s.delDictType, core.RequirePerm("system:dict:remove"))
		core.Get(r, "/system/dict/data/type/{dictType}", s.listDictData, core.RequirePerm("system:dict:query"))

		// 参数管理
		core.Get(r, "/system/config/list", s.listConfigs, core.RequirePerm("system:config:list"))
		core.Get(r, "/system/config/{configId}", s.getConfig, core.RequirePerm("system:config:query"))
		core.Get(r, "/system/config/configKey/{configKey}", s.getConfigValue, core.RequirePerm("system:config:query"))
		core.Post(r, "/system/config", s.addConfig, core.RequirePerm("system:config:add"))
		core.Put(r, "/system/config", s.editConfig, core.RequirePerm("system:config:edit"))
		core.Delete(r, "/system/config/{configId}", s.delConfig, core.RequirePerm("system:config:remove"))

		// 操作日志（查询走管理端权限，写入异步）
		core.Get(r, "/monitor/operlog/list", s.listOperLogs, core.RequirePerm("monitor:operlog:list"))
		core.Delete(r, "/monitor/operlog/clean", s.cleanOperLogs, core.RequirePerm("monitor:operlog:remove"))
		core.Delete(r, "/monitor/operlog/{operIds}", s.delOperLogs, core.RequirePerm("monitor:operlog:remove"))

		// 登录日志（解锁为独立 perm；unlock 前端走 GET /monitor/logininfor/unlock/{userName}）
		core.Get(r, "/monitor/logininfor/list", s.listLogininfors, core.RequirePerm("monitor:logininfor:list"))
		core.Delete(r, "/monitor/logininfor/clean", s.cleanLogininfors, core.RequirePerm("monitor:logininfor:remove"))
		core.Get(r, "/monitor/logininfor/unlock/{userName}", s.unlockLogininfor, core.RequirePerm("monitor:logininfor:unlock"))
		core.Delete(r, "/monitor/logininfor/{infoIds}", s.delLogininfors, core.RequirePerm("monitor:logininfor:remove"))

		// ---- 官方前端（ruoyi-ui v3.9.2）必需的补充端点 ----
		core.Get(r, "/captchaImage", auth.captchaImage, core.Public())
		core.Get(r, "/getRouters", auth.getRouters, core.RequireAuth())
		core.Get(r, "/system/user/{$}", s.userBlank, core.RequireAuth())
		core.Get(r, "/system/user/deptTree", s.deptTreeSelect, core.RequireAuth())
		core.Put(r, "/system/user/changeStatus", s.changeUserStatus, core.RequirePerm("system:user:edit"))
		core.Put(r, "/system/user/resetPwd", s.resetUserPwd, core.RequirePerm("system:user:resetPwd"))
		core.Get(r, "/system/user/authRole/{userId}", s.userAuthRole, core.RequirePerm("system:user:query"))
		core.Put(r, "/system/user/authRole", s.insertUserAuthRole, core.RequirePerm("system:user:edit"))
		core.Get(r, "/system/user/profile", s.getProfile, core.RequireAuth())
		core.Put(r, "/system/user/profile", s.editProfile, core.RequireAuth())
		core.Put(r, "/system/user/profile/updatePwd", s.updateProfilePwd, core.RequireAuth())
		core.Get(r, "/system/role/authUser/allocatedList", s.allocatedUsers, core.RequirePerm("system:role:list"))
		core.Get(r, "/system/role/authUser/unallocatedList", s.unallocatedUsers, core.RequirePerm("system:role:list"))
		core.Put(r, "/system/role/authUser/cancel", s.cancelAuthUser, core.RequirePerm("system:role:edit"))
		core.Put(r, "/system/role/authUser/cancelAll", s.cancelAuthUserAll, core.RequirePerm("system:role:edit"))
		core.Put(r, "/system/role/authUser/selectAll", s.selectAllAuthUser, core.RequirePerm("system:role:edit"))
		core.Put(r, "/system/role/changeStatus", s.changeRoleStatus, core.RequirePerm("system:role:edit"))
		core.Put(r, "/system/role/dataScope", s.roleDataScope, core.RequirePerm("system:role:edit"))
		core.Get(r, "/system/role/deptTree/{roleId}", s.roleDeptTree, core.RequirePerm("system:role:query"))
		core.Get(r, "/system/menu/treeselect", s.menuTreeSelect, core.RequireAuth())
		core.Get(r, "/system/menu/roleMenuTreeselect/{roleId}", s.roleMenuTreeSelect, core.RequirePerm("system:role:query"))
		core.Put(r, "/system/menu/updateSort", s.updateMenuSort, core.RequirePerm("system:menu:edit"))
		core.Get(r, "/system/dept/treeselect", s.deptTreeSelect, core.RequireAuth())
		core.Get(r, "/system/dept/list/exclude/{deptId}", s.listDeptsExclude, core.RequirePerm("system:dept:list"))
		core.Put(r, "/system/dept/updateSort", s.updateDeptSort, core.RequirePerm("system:dept:edit"))
		core.Get(r, "/system/dict/type/optionselect", s.dictTypeOptionSelect, core.RequireAuth())
		core.Delete(r, "/system/dict/type/refreshCache", s.refreshDictCache, core.RequirePerm("system:dict:remove"))
		core.Get(r, "/system/dict/data/list", s.listDictDataPaged, core.RequirePerm("system:dict:list"))
		core.Get(r, "/system/dict/data/{dictCode}", s.getDictData, core.RequirePerm("system:dict:query"))
		core.Post(r, "/system/dict/data", s.addDictData, core.RequirePerm("system:dict:add"))
		core.Put(r, "/system/dict/data", s.editDictData, core.RequirePerm("system:dict:edit"))
		core.Delete(r, "/system/dict/data/{dictCode}", s.delDictData, core.RequirePerm("system:dict:remove"))
		core.Delete(r, "/system/config/refreshCache", s.refreshConfigCache, core.RequirePerm("system:config:remove"))
		core.Get(r, "/system/post/list", s.listPosts, core.RequirePerm("system:post:list"))
		core.Get(r, "/system/post/{postId}", s.getPost, core.RequirePerm("system:post:query"))
		core.Post(r, "/system/post", s.addPost, core.RequirePerm("system:post:add"))
		core.Put(r, "/system/post", s.editPost, core.RequirePerm("system:post:edit"))
		core.Delete(r, "/system/post/{postId}", s.delPost, core.RequirePerm("system:post:remove"))
		core.Get(r, "/system/notice/list", s.listNotices, core.RequirePerm("system:notice:list"))
		core.Get(r, "/system/notice/{noticeId}", s.getNotice, core.RequirePerm("system:notice:query"))
		core.Post(r, "/system/notice", s.addNotice, core.RequirePerm("system:notice:add"))
		core.Put(r, "/system/notice", s.editNotice, core.RequirePerm("system:notice:edit"))
		core.Delete(r, "/system/notice/{noticeId}", s.delNotice, core.RequirePerm("system:notice:remove"))
	}}
}
