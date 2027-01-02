package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/kit/data"
	"github.com/RunningShrimp/ggo/kit/data/sqltx"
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
	tx   spi.TxManager
	logs LogEnqueuer
}

// LogEnqueuer 由 main 注入（kit/jobs Worker 或同步实现）。
type LogEnqueuer interface {
	EnqueueOperLog(ctx context.Context, e OperLogR)
}

// StoreOption 是 NewStore 的函数式选项（GGO008）。
type StoreOption func(*Store) error

// WithDB 注入数据库连接池。
func WithDB(db *sql.DB) StoreOption {
	return func(s *Store) error {
		if db == nil {
			return fmt.Errorf("ruoyi: nil db")
		}
		s.db = db
		return nil
	}
}

// WithLogs 注入操作日志队列。
func WithLogs(logs LogEnqueuer) StoreOption {
	return func(s *Store) error { s.logs = logs; return nil }
}

// NewStore 构造期校验持有连接。
func NewStore(opts ...StoreOption) (*Store, error) {
	s := &Store{}
	for _, opt := range opts {
		if opt != nil {
			if err := opt(s); err != nil {
				return nil, err
			}
		}
	}
	if s.db == nil {
		return nil, fmt.Errorf("ruoyi: nil db")
	}
	txMgr, err := data.NewTxManager(data.WithDB(s.db))
	if err != nil {
		return nil, fmt.Errorf("ruoyi: tx manager: %w", err)
	}
	s.tx = txMgr
	return s, nil
}

// PageReq 分页参数（RuoYi：pageNum/pageSize）。
type PageReq struct {
	PageNum  int64 `json:"-" query:"pageNum" default:"1" validate:"min=1,max=100000"`
	PageSize int64 `json:"-" query:"pageSize" default:"10" validate:"min=1,max=100"`
}

func (p PageReq) offset() int64 { return (p.PageNum - 1) * p.PageSize }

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
	PageReq
	UserName    string `json:"-" query:"userName"`
	Phonenumber string `json:"-" query:"phonenumber"`
	Status      string `json:"-" query:"status"`
	DeptID      int64  `json:"-" query:"deptId"`
}

func (s *Store) listUsers(ctx context.Context, req *UserListReq) (*TableR[SysUser], error) {
	args := []any{}
	where := " WHERE del_flag = '0'" +
		clause("user_name", req.UserName, &args) +
		clause("phonenumber", req.Phonenumber, &args) +
		clauseEq("status", req.Status, &args)
	if req.DeptID > 0 {
		where += " AND dept_id IN (SELECT dept_id FROM sys_dept" +
			" WHERE dept_id = ? OR (',' || ancestors || ',') LIKE '%,' || ? || ',%')"
		args = append(args, req.DeptID, strconv.FormatInt(req.DeptID, 10))
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(1) FROM sys_user"+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("ruoyi: count users: %w", err)
	}
	args = append(args, req.PageSize, req.offset())
	rows, err := s.db.QueryContext(ctx,
		`SELECT user_id, dept_id, user_name, nick_name, email, phonenumber, sex, status, create_time, remark
		 FROM sys_user`+where+` ORDER BY user_id LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list users: %w", err)
	}
	defer rows.Close()
	list := []SysUser{}
	for rows.Next() {
		var u SysUser
		if err := rows.Scan(
			&u.UserID, &u.DeptID, &u.UserName, &u.NickName, &u.Email,
			&u.Phonenumber, &u.Sex, &u.Status, &u.CreateTime, &u.Remark,
		); err != nil {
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
	UserID int64 `path:"userId" validate:"required,min=1"`
}

type UserAddReq struct {
	UserID      int64   `json:"-"`
	DeptID      int64   `json:"deptId"`
	UserName    string  `json:"userName" validate:"required,min=2,max=30"`
	NickName    string  `json:"nickName" validate:"required,min=1,max=30"`
	Password    string  `json:"password" validate:"omitempty,min=5,max=20"`
	Status      string  `json:"status"`
	Email       string  `json:"email"`
	Phonenumber string  `json:"phonenumber"`
	Sex         string  `json:"sex"`
	Remark      string  `json:"remark"`
	RoleIDs     []int64 `json:"roleIds"`
}

func (s *Store) addUser(ctx context.Context, req *UserAddReq) (*R, error) {
	if err := s.checkAssignRolesAllowed(ctx, req.RoleIDs); err != nil {
		return nil, err
	}
	var exists int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM sys_user WHERE user_name = ?`, req.UserName).Scan(&exists); err != nil {
		return nil, fmt.Errorf("ruoyi: check username: %w", err)
	}
	if exists > 0 {
		return &R{}, contract.NewError(contract.KindConflict, "", "新增用户'"+req.UserName+"'失败，登录账号已存在")
	}
	pwd := req.Password
	if pwd == "" {
		const initPwdQ = `SELECT config_value FROM sys_config WHERE config_key = 'sys.user.initPassword'`
		if err := s.db.QueryRowContext(ctx, initPwdQ).Scan(&pwd); err != nil && !errors.Is(err, sql.ErrNoRows) {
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

	if err := s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		exec := sqltx.Executor(txCtx, s.db)
		res, err := exec.ExecContext(txCtx,
			`INSERT INTO sys_user (
				dept_id, user_name, nick_name, email, phonenumber, sex,
				password, status, create_by, create_time, remark)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			req.DeptID, req.UserName, req.NickName, req.Email, req.Phonenumber, req.Sex, string(hash), req.Status,
			userName(txCtx), nowSeconds(), req.Remark)
		if err != nil {
			return fmt.Errorf("ruoyi: insert user: %w", err)
		}
		uid, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("ruoyi: last insert id: %w", err)
		}
		for _, rid := range req.RoleIDs {
			const linkRoleQ = `INSERT OR IGNORE INTO sys_user_role (user_id, role_id) VALUES (?, ?)`
			if _, err := exec.ExecContext(txCtx, linkRoleQ, uid, rid); err != nil {
				return fmt.Errorf("ruoyi: link role: %w", err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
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

func (s *Store) getUser(ctx context.Context, req *UserGetReq) (*UserGetResp, error) {
	var u SysUser
	err := s.db.QueryRowContext(ctx,
		`SELECT user_id, dept_id, user_name, nick_name, email, phonenumber, sex, status, create_time, remark
		 FROM sys_user WHERE user_id = ? AND del_flag = '0'`, req.UserID).
		Scan(
			&u.UserID, &u.DeptID, &u.UserName, &u.NickName, &u.Email,
			&u.Phonenumber, &u.Sex, &u.Status, &u.CreateTime, &u.Remark,
		)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errUserNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("ruoyi: get user: %w", err)
	}
	posts, err := s.listAllPosts(ctx)
	if err != nil {
		return nil, err
	}
	roles, err := s.listAllRoles(ctx)
	if err != nil {
		return nil, err
	}
	roleIDs, err := s.userRoleIDs(ctx, req.UserID)
	if err != nil {
		return nil, err
	}
	postIDs, err := s.userPostIDs(ctx, req.UserID)
	if err != nil {
		return nil, err
	}
	u.RoleIDs = roleIDs
	return &UserGetResp{
		Code: 200, Msg: "操作成功", Data: &u,
		Posts: posts, Roles: roles, PostIDs: postIDs, RoleIDs: roleIDs,
	}, nil
}

func (s *Store) editUser(ctx context.Context, req *UserBody) (*R, error) {
	if req.UserID <= 0 {
		return nil, contract.NewError(contract.KindInvalidArgument, "", "userId 必须为正整数")
	}
	if req.UserID == 1 {
		return nil, errAdminProtected
	}
	if err := s.checkAssignRolesAllowed(ctx, req.RoleIDs); err != nil {
		return nil, err
	}
	if err := s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		exec := sqltx.Executor(txCtx, s.db)
		if !isSuperAdmin(txCtx) {
			isAdmin, err := s.isTargetAdminUser(txCtx, exec, req.UserID)
			if err != nil {
				return err
			}
			if isAdmin {
				return errAdminProtected
			}
		}
		res, err := exec.ExecContext(txCtx,
			`UPDATE sys_user SET dept_id = ?, nick_name = ?, email = ?, phonenumber = ?,
				sex = ?, status = ?, update_by = ?, update_time = ?, remark = ?
			 WHERE user_id = ? AND del_flag = '0'`,
			req.DeptID, req.NickName, req.Email, req.Phonenumber, req.Sex, req.Status,
			userName(txCtx), nowSeconds(), req.Remark, req.UserID)
		if err != nil {
			return fmt.Errorf("ruoyi: update user: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return fmt.Errorf("ruoyi: update user rows: %w", err)
		} else if n == 0 {
			return errUserNotFound
		}
		if _, err := exec.ExecContext(txCtx, `DELETE FROM sys_user_role WHERE user_id = ?`, req.UserID); err != nil {
			return fmt.Errorf("ruoyi: clear roles: %w", err)
		}
		for _, rid := range req.RoleIDs {
			const linkRoleQ = `INSERT OR IGNORE INTO sys_user_role (user_id, role_id) VALUES (?, ?)`
			if _, err := exec.ExecContext(txCtx, linkRoleQ, req.UserID, rid); err != nil {
				return fmt.Errorf("ruoyi: link role: %w", err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return rc(), nil
}

type UserDelReq struct {
	// 逗号分隔的 ID 列表（与若依一致：DELETE /system/user/{userId} 传 "1,2,3"）。
	UserIDs string `path:"userId" validate:"required"`
}

func (s *Store) delUser(ctx context.Context, req *UserDelReq) (*R, error) {
	ids, err := parseIntList(req.UserIDs)
	if err != nil {
		return nil, contract.NewError(contract.KindInvalidArgument, "", "删除用户参数错误，ID 列表格式应为 '1,2,3'")
	}
	for _, id := range ids {
		if id == 1 {
			return nil, errAdminProtected
		}
	}
	if err := s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		exec := sqltx.Executor(txCtx, s.db)
		if !isSuperAdmin(txCtx) {
			for _, id := range ids {
				isAdmin, err := s.isTargetAdminUser(txCtx, exec, id)
				if err != nil {
					return err
				}
				if isAdmin {
					return errAdminProtected
				}
			}
		}
		for _, id := range ids {
			if _, err := exec.ExecContext(txCtx,
				`UPDATE sys_user SET del_flag = '2', update_by = ?, update_time = ? WHERE user_id = ?`,
				userName(txCtx), nowSeconds(), id); err != nil {
				return fmt.Errorf("ruoyi: delete user: %w", err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return rc(), nil
}

// ---- 角色管理 ----

type RoleListReq struct {
	PageReq
	RoleName string `json:"-" query:"roleName"`
	RoleKey  string `json:"-" query:"roleKey"`
	Status   string `json:"-" query:"status"`
}

func (s *Store) listRoles(ctx context.Context, req *RoleListReq) (*TableR[RoleR], error) {
	args := []any{}
	where := " WHERE del_flag = '0'" +
		clause("role_name", req.RoleName, &args) +
		clause("role_key", req.RoleKey, &args) +
		clauseEq("status", req.Status, &args)
	var total int64
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(1) FROM sys_role"+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("ruoyi: count roles: %w", err)
	}
	args = append(args, req.PageSize, req.offset())
	rows, err := s.db.QueryContext(ctx,
		`SELECT role_id, role_name, role_key, role_sort, data_scope, status, remark, create_time
		 FROM sys_role`+where+` ORDER BY role_sort LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list roles: %w", err)
	}
	defer rows.Close()
	list := []RoleR{}
	for rows.Next() {
		var r RoleR
		if err := rows.Scan(
			&r.RoleID, &r.RoleName, &r.RoleKey, &r.RoleSort,
			&r.DataScope, &r.Status, &r.Remark, &r.CreateTime,
		); err != nil {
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

func (s *Store) checkAssignRolesAllowed(ctx context.Context, roleIDs []int64) error {
	if isSuperAdmin(ctx) || len(roleIDs) == 0 {
		return nil
	}
	placeholders := make([]string, 0, len(roleIDs))
	args := make([]any, 0, len(roleIDs))
	for _, rid := range roleIDs {
		if rid == 1 {
			return errAdminProtected
		}
		var roleKey string
		err := s.db.QueryRowContext(ctx,
			`SELECT role_key FROM sys_role WHERE role_id = ? AND del_flag = '0'`, rid).Scan(&roleKey)
		if errors.Is(err, sql.ErrNoRows) {
			return errRoleNotFound
		}
		if err != nil {
			return fmt.Errorf("ruoyi: query role %d: %w", rid, err)
		}
		if roleKey == "admin" {
			return errAdminProtected
		}
		placeholders = append(placeholders, "?")
		args = append(args, rid)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT menu_id FROM sys_role_menu WHERE role_id IN (`+strings.Join(placeholders, ",")+`)`, args...)
	if err != nil {
		return fmt.Errorf("ruoyi: query assigned role menus: %w", err)
	}
	defer rows.Close()
	var menuIDs []int64
	for rows.Next() {
		var mid int64
		if err := rows.Scan(&mid); err != nil {
			return fmt.Errorf("ruoyi: scan assigned role menu: %w", err)
		}
		menuIDs = append(menuIDs, mid)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("ruoyi: assigned role menus rows: %w", err)
	}
	return s.checkRoleMenusAllowed(ctx, menuIDs)
}

func (s *Store) checkMenuPermAllowed(ctx context.Context, perm string) error {
	perm = strings.TrimSpace(perm)
	if isSuperAdmin(ctx) || perm == "" {
		return nil
	}
	userID, err := strconv.ParseInt(userName(ctx), 10, 64)
	if err != nil {
		return fmt.Errorf("ruoyi: parse user id: %w", err)
	}
	n, err := queryInt64(ctx, s.db,
		`SELECT COUNT(1) FROM sys_menu m
		 JOIN sys_role_menu rm ON rm.menu_id = m.menu_id
		 JOIN sys_user_role ur ON ur.role_id = rm.role_id
		 JOIN sys_role r ON r.role_id = ur.role_id
		 WHERE ur.user_id = ? AND r.status = '0' AND r.del_flag = '0' AND m.status = '0' AND m.perms = ?`,
		userID, perm)
	if err != nil {
		return fmt.Errorf("ruoyi: check caller perm: %w", err)
	}
	if n == 0 {
		return errAdminProtected
	}
	return nil
}

func (s *Store) checkRoleMenusAllowed(ctx context.Context, menuIDs []int64) error {
	if isSuperAdmin(ctx) || len(menuIDs) == 0 {
		return nil
	}
	userID, err := strconv.ParseInt(userName(ctx), 10, 64)
	if err != nil {
		return fmt.Errorf("ruoyi: parse user id: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT rm.menu_id FROM sys_role_menu rm
		 JOIN sys_user_role ur ON ur.role_id = rm.role_id
		 JOIN sys_role r ON r.role_id = ur.role_id
		 WHERE ur.user_id = ? AND r.status = '0' AND r.del_flag = '0'`, userID)
	if err != nil {
		return fmt.Errorf("ruoyi: query caller menus: %w", err)
	}
	defer rows.Close()
	held := map[int64]bool{}
	for rows.Next() {
		var mid int64
		if err := rows.Scan(&mid); err != nil {
			return fmt.Errorf("ruoyi: scan caller menu: %w", err)
		}
		held[mid] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("ruoyi: caller menus rows: %w", err)
	}
	for _, mid := range menuIDs {
		if !held[mid] {
			return errAdminProtected
		}
	}
	return nil
}

func (s *Store) addRole(ctx context.Context, req *RoleBody) (*R, error) {
	if req.RoleKey == "admin" && !isSuperAdmin(ctx) {
		return nil, errAdminProtected
	}
	if err := s.checkRoleMenusAllowed(ctx, req.MenuIDs); err != nil {
		return nil, err
	}
	var exists int64
	const q = `SELECT COUNT(1) FROM sys_role WHERE role_key = ?`
	if err := s.db.QueryRowContext(ctx, q, req.RoleKey).Scan(&exists); err != nil {
		return nil, fmt.Errorf("ruoyi: check role key: %w", err)
	}
	if exists > 0 {
		return nil, contract.NewError(contract.KindConflict, "", "新增角色'"+req.RoleName+"'失败，角色权限已存在")
	}
	if err := s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		exec := sqltx.Executor(txCtx, s.db)
		res, err := exec.ExecContext(txCtx,
			`INSERT INTO sys_role (role_name, role_key, role_sort, data_scope, status, create_by, create_time, remark)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			req.RoleName, req.RoleKey, req.RoleSort, defaultDataScope(req.DataScope),
			req.Status, userName(txCtx), nowSeconds(), req.Remark)
		if err != nil {
			return fmt.Errorf("ruoyi: insert role: %w", err)
		}
		rid, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("ruoyi: last insert id: %w", err)
		}
		for _, mid := range req.MenuIDs {
			const linkMenuQ = `INSERT OR IGNORE INTO sys_role_menu (role_id, menu_id) VALUES (?, ?)`
			if _, err := exec.ExecContext(txCtx, linkMenuQ, rid, mid); err != nil {
				return fmt.Errorf("ruoyi: link menu: %w", err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return rc(), nil
}

type RoleGetReq struct {
	RoleID int64 `path:"roleId" validate:"required,min=1"`
}

func (s *Store) getRole(ctx context.Context, req *RoleGetReq) (*RoleR, error) {
	var r RoleR
	err := s.db.QueryRowContext(ctx,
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

func (s *Store) isRoleAdmin(ctx context.Context, exec sqltx.DBTX, roleID int64) (bool, error) {
	if roleID == 1 {
		return true, nil
	}
	var n int64
	if err := exec.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM sys_role WHERE role_id = ? AND role_key = 'admin' AND del_flag = '0'`,
		roleID).Scan(&n); err != nil {
		return false, fmt.Errorf("ruoyi: check admin role: %w", err)
	}
	return n > 0, nil
}

func (s *Store) editRole(ctx context.Context, req *RoleBody) (*R, error) {
	if req.RoleID <= 0 {
		return nil, contract.NewError(contract.KindInvalidArgument, "", "roleId 必须为正整数")
	}
	if (req.RoleID == 1 || req.RoleKey == "admin") && !isSuperAdmin(ctx) {
		return nil, errAdminProtected
	}
	if err := s.checkRoleMenusAllowed(ctx, req.MenuIDs); err != nil {
		return nil, err
	}
	if err := s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		exec := sqltx.Executor(txCtx, s.db)
		if !isSuperAdmin(txCtx) {
			isAdmin, err := s.isRoleAdmin(txCtx, exec, req.RoleID)
			if err != nil {
				return err
			}
			if isAdmin {
				return errAdminProtected
			}
		}
		res, err := exec.ExecContext(txCtx,
			`UPDATE sys_role SET role_name = ?, role_key = ?, role_sort = ?, data_scope = ?,
				status = ?, update_by = ?, update_time = ?, remark = ?
			 WHERE role_id = ? AND del_flag = '0'`,
			req.RoleName, req.RoleKey, req.RoleSort, defaultDataScope(req.DataScope),
			req.Status, userName(txCtx), nowSeconds(), req.Remark, req.RoleID)
		if err != nil {
			return fmt.Errorf("ruoyi: update role: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return fmt.Errorf("ruoyi: update role rows: %w", err)
		} else if n == 0 {
			return errRoleNotFound
		}
		if _, err := exec.ExecContext(txCtx, `DELETE FROM sys_role_menu WHERE role_id = ?`, req.RoleID); err != nil {
			return fmt.Errorf("ruoyi: clear menus: %w", err)
		}
		for _, mid := range req.MenuIDs {
			const linkMenuQ = `INSERT OR IGNORE INTO sys_role_menu (role_id, menu_id) VALUES (?, ?)`
			if _, err := exec.ExecContext(txCtx, linkMenuQ, req.RoleID, mid); err != nil {
				return fmt.Errorf("ruoyi: link menu: %w", err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return rc(), nil
}

type RoleDelReq struct {
	// 逗号分隔的 ID 列表（与若依一致：DELETE /system/role/{roleId} 传 "1,2,3"）。
	RoleIDs string `path:"roleId" validate:"required"`
}

func (s *Store) delRole(ctx context.Context, req *RoleDelReq) (*R, error) {
	ids, err := parseIntList(req.RoleIDs)
	if err != nil {
		return nil, contract.NewError(contract.KindInvalidArgument, "", "删除角色参数错误，ID 列表格式应为 '1,2,3'")
	}
	for _, id := range ids {
		if id == 1 {
			return &R{}, contract.NewError(contract.KindForbidden, "", "不允许操作内置管理员角色")
		}
	}
	if err := s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		exec := sqltx.Executor(txCtx, s.db)
		if !isSuperAdmin(txCtx) {
			for _, id := range ids {
				isAdmin, err := s.isRoleAdmin(txCtx, exec, id)
				if err != nil {
					return err
				}
				if isAdmin {
					return errAdminProtected
				}
			}
		}
		for _, id := range ids {
			if _, err := exec.ExecContext(txCtx,
				`UPDATE sys_role SET del_flag = '2', update_by = ?, update_time = ? WHERE role_id = ?`,
				userName(txCtx), nowSeconds(), id); err != nil {
				return fmt.Errorf("ruoyi: delete role: %w", err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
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
	MenuName string `json:"-" query:"menuName"`
	Status   string `json:"-" query:"status"`
}

func (s *Store) listMenus(ctx context.Context, req *MenuListReq) (*DataR[[]MenuR], error) {
	args := []any{}
	where := " WHERE 1=1" + clause("menu_name", req.MenuName, &args) + clauseEq("status", req.Status, &args)
	rows, err := s.db.QueryContext(ctx,
		`SELECT menu_id, menu_name, parent_id, order_num, path, component,
			menu_type, visible, status, perms, icon, create_time
		 FROM sys_menu`+where+` ORDER BY parent_id, order_num`, args...)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list menus: %w", err)
	}
	defer rows.Close()
	list := []MenuR{}
	for rows.Next() {
		var m MenuR
		if err := rows.Scan(
			&m.MenuID, &m.MenuName, &m.ParentID, &m.OrderNum, &m.Path, &m.Component,
			&m.MenuType, &m.Visible, &m.Status, &m.Perms, &m.Icon, &m.CreateTime,
		); err != nil {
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

func (s *Store) addMenu(ctx context.Context, req *MenuBody) (*R, error) {
	if err := s.checkMenuPermAllowed(ctx, req.Perms); err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO sys_menu (
			menu_name, parent_id, order_num, path, component, menu_type,
			visible, status, perms, icon, create_by, create_time)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		req.MenuName, req.ParentID, req.OrderNum, req.Path, req.Component, req.MenuType, req.Visible, req.Status,
		req.Perms, req.Icon, userName(ctx), nowSeconds()); err != nil {
		return nil, fmt.Errorf("ruoyi: insert menu: %w", err)
	}
	return rc(), nil
}

type MenuGetReq struct {
	MenuID int64 `path:"menuId" validate:"required,min=1"`
}

func (s *Store) getMenu(ctx context.Context, req *MenuGetReq) (*MenuR, error) {
	var m MenuR
	err := s.db.QueryRowContext(ctx,
		`SELECT menu_id, menu_name, parent_id, order_num, path, component,
			menu_type, visible, status, perms, icon, create_time
		 FROM sys_menu WHERE menu_id = ?`, req.MenuID).
		Scan(
			&m.MenuID, &m.MenuName, &m.ParentID, &m.OrderNum, &m.Path, &m.Component,
			&m.MenuType, &m.Visible, &m.Status, &m.Perms, &m.Icon, &m.CreateTime,
		)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errMenuNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("ruoyi: get menu: %w", err)
	}
	return &m, nil
}

func (s *Store) checkExistingMenuEditable(ctx context.Context, menuID int64) error {
	var existingPerms string
	err := s.db.QueryRowContext(ctx, `SELECT perms FROM sys_menu WHERE menu_id = ?`, menuID).Scan(&existingPerms)
	if errors.Is(err, sql.ErrNoRows) {
		return errMenuNotFound
	}
	if err != nil {
		return fmt.Errorf("ruoyi: load menu perms: %w", err)
	}
	if isSuperAdmin(ctx) {
		return nil
	}
	if strings.TrimSpace(existingPerms) == "" {
		return errAdminProtected
	}
	return s.checkMenuPermAllowed(ctx, existingPerms)
}

func (s *Store) editMenu(ctx context.Context, req *MenuBody) (*R, error) {
	if req.MenuID <= 0 {
		return nil, contract.NewError(contract.KindInvalidArgument, "", "menuId 必须为正整数")
	}
	if req.MenuID == req.ParentID {
		return &R{}, contract.NewError(contract.KindInvalidArgument, "", "修改菜单失败，上级菜单不能选择自己")
	}
	if err := s.checkExistingMenuEditable(ctx, req.MenuID); err != nil {
		return nil, err
	}
	if err := s.checkMenuPermAllowed(ctx, req.Perms); err != nil {
		return nil, err
	}
	seen := map[int64]bool{req.MenuID: true}
	for cur := req.ParentID; cur > 0; {
		if seen[cur] {
			return &R{}, contract.NewError(contract.KindInvalidArgument, "", "修改菜单失败，上级菜单不能是自己的子菜单")
		}
		seen[cur] = true
		var next int64
		if err := s.db.QueryRowContext(ctx, `SELECT parent_id FROM sys_menu WHERE menu_id = ?`, cur).Scan(&next); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return &R{}, errMenuNotFound
			}
			return nil, fmt.Errorf("ruoyi: check menu parent: %w", err)
		}
		cur = next
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE sys_menu SET menu_name = ?, parent_id = ?, order_num = ?, path = ?, component = ?,
			menu_type = ?, visible = ?, status = ?, perms = ?, icon = ?, update_by = ?, update_time = ?
		 WHERE menu_id = ?`,
		req.MenuName, req.ParentID, req.OrderNum, req.Path, req.Component, req.MenuType, req.Visible, req.Status,
		req.Perms, req.Icon, userName(ctx), nowSeconds(), req.MenuID)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: update menu: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return nil, fmt.Errorf("ruoyi: update menu rows: %w", err)
	} else if n == 0 {
		return nil, errMenuNotFound
	}
	return rc(), nil
}

func (s *Store) delMenu(ctx context.Context, req *MenuGetReq) (*R, error) {
	if err := s.checkExistingMenuEditable(ctx, req.MenuID); err != nil {
		return nil, err
	}
	var children int64
	const q = `SELECT COUNT(1) FROM sys_menu WHERE parent_id = ?`
	if err := s.db.QueryRowContext(ctx, q, req.MenuID).Scan(&children); err != nil {
		return nil, fmt.Errorf("ruoyi: count children: %w", err)
	}
	if children > 0 {
		return &R{}, contract.NewError(contract.KindConflict, "", "存在子菜单,不允许删除")
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sys_menu WHERE menu_id = ?`, req.MenuID); err != nil {
		return nil, fmt.Errorf("ruoyi: delete menu: %w", err)
	}
	return rc(), nil
}

// ---- 部门管理 ----

type DeptListReq struct {
	DeptName string `json:"-" query:"deptName"`
	Status   string `json:"-" query:"status"`
}

func (s *Store) listDepts(ctx context.Context, req *DeptListReq) (*DataR[[]DeptR], error) {
	args := []any{}
	where := " WHERE del_flag = '0'" + clause("dept_name", req.DeptName, &args) + clauseEq("status", req.Status, &args)
	rows, err := s.db.QueryContext(ctx,
		`SELECT dept_id, parent_id, ancestors, dept_name, order_num, leader, status, create_time
		 FROM sys_dept`+where+` ORDER BY parent_id, order_num`, args...)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list depts: %w", err)
	}
	defer rows.Close()
	list := []DeptR{}
	for rows.Next() {
		var d DeptR
		if err := rows.Scan(
			&d.DeptID, &d.ParentID, &d.Ancestors, &d.DeptName,
			&d.OrderNum, &d.Leader, &d.Status, &d.CreateTime,
		); err != nil {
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

func (s *Store) addDept(ctx context.Context, req *DeptBody) (*R, error) {
	var ancestors, parentStatus string
	if req.ParentID > 0 {
		if err := s.db.QueryRowContext(ctx,
			`SELECT ancestors, status FROM sys_dept WHERE dept_id = ? AND del_flag = '0'`, req.ParentID).
			Scan(&ancestors, &parentStatus); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return &R{}, errDeptNotFound
			}
			return nil, fmt.Errorf("ruoyi: parent ancestors: %w", err)
		}
		if parentStatus != "0" {
			return &R{}, contract.NewError(contract.KindConflict, "", "上级部门已停用，不允许新增")
		}
		ancestors = ancestors + "," + fmt.Sprintf("%d", req.ParentID)
	} else {
		ancestors = "0"
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO sys_dept (parent_id, ancestors, dept_name, order_num, leader, status, create_by, create_time)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		req.ParentID, ancestors, req.DeptName, req.OrderNum,
		req.Leader, req.Status, userName(ctx), nowSeconds()); err != nil {
		return nil, fmt.Errorf("ruoyi: insert dept: %w", err)
	}
	return rc(), nil
}

type DeptGetReq struct {
	DeptID int64 `path:"deptId" validate:"required,min=1"`
}

func (s *Store) getDept(ctx context.Context, req *DeptGetReq) (*DeptR, error) {
	var d DeptR
	err := s.db.QueryRowContext(ctx,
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

func (s *Store) editDept(ctx context.Context, req *DeptBody) (*R, error) {
	if req.DeptID == req.ParentID {
		return &R{}, contract.NewError(contract.KindInvalidArgument, "", "修改部门失败，上级部门不能是自己")
	}
	if err := s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		exec := sqltx.Executor(txCtx, s.db)
		var oldAncestors string
		err := exec.QueryRowContext(txCtx,
			`SELECT ancestors FROM sys_dept WHERE dept_id = ? AND del_flag = '0'`, req.DeptID).Scan(&oldAncestors)
		if errors.Is(err, sql.ErrNoRows) {
			return errDeptNotFound
		}
		if err != nil {
			return fmt.Errorf("ruoyi: load dept ancestors: %w", err)
		}
		newAncestors := "0"
		if req.ParentID > 0 {
			var parentAncestors string
			err := exec.QueryRowContext(txCtx,
				`SELECT ancestors FROM sys_dept WHERE dept_id = ? AND del_flag = '0'`, req.ParentID).Scan(&parentAncestors)
			if errors.Is(err, sql.ErrNoRows) {
				return errDeptNotFound
			}
			if err != nil {
				return fmt.Errorf("ruoyi: load parent dept ancestors: %w", err)
			}
			idStr := strconv.FormatInt(req.DeptID, 10)
			if strings.Contains(","+parentAncestors+",", ","+idStr+",") {
				return contract.NewError(contract.KindInvalidArgument, "", "修改部门失败，上级部门不能是自己的子部门")
			}
			newAncestors = parentAncestors + "," + strconv.FormatInt(req.ParentID, 10)
		}
		if _, err := exec.ExecContext(txCtx,
			`UPDATE sys_dept SET parent_id = ?, ancestors = ?, dept_name = ?, order_num = ?,
				leader = ?, status = ?, update_by = ?, update_time = ?
			 WHERE dept_id = ? AND del_flag = '0'`,
			req.ParentID, newAncestors, req.DeptName, req.OrderNum, req.Leader,
			req.Status, userName(txCtx), nowSeconds(), req.DeptID); err != nil {
			return fmt.Errorf("ruoyi: update dept: %w", err)
		}
		if newAncestors != oldAncestors {
			if err := recomputeDeptDescendants(txCtx, exec, req.DeptID, oldAncestors, newAncestors); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return rc(), nil
}

type deptDescRow struct {
	id  int64
	anc string
}

func loadDeptDescendants(ctx context.Context, exec sqltx.DBTX, oldPrefix string) ([]deptDescRow, error) {
	rows, err := exec.QueryContext(ctx,
		`SELECT dept_id, ancestors FROM sys_dept WHERE ancestors = ? OR ancestors LIKE ?`,
		oldPrefix, oldPrefix+",%")
	if err != nil {
		return nil, fmt.Errorf("ruoyi: query descendant depts: %w", err)
	}
	defer rows.Close()
	var descendants []deptDescRow
	for rows.Next() {
		var d deptDescRow
		if err := rows.Scan(&d.id, &d.anc); err != nil {
			return nil, fmt.Errorf("ruoyi: scan descendant dept: %w", err)
		}
		descendants = append(descendants, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ruoyi: descendant dept rows: %w", err)
	}
	return descendants, nil
}

func recomputeDeptDescendants(
	ctx context.Context, exec sqltx.DBTX, deptID int64, oldAncestors, newAncestors string,
) error {
	idStr := strconv.FormatInt(deptID, 10)
	oldPrefix := oldAncestors + "," + idStr
	newPrefix := newAncestors + "," + idStr
	descendants, err := loadDeptDescendants(ctx, exec, oldPrefix)
	if err != nil {
		return err
	}
	for _, d := range descendants {
		updated := newPrefix + strings.TrimPrefix(d.anc, oldPrefix)
		if _, err := exec.ExecContext(ctx,
			`UPDATE sys_dept SET ancestors = ? WHERE dept_id = ?`, updated, d.id); err != nil {
			return fmt.Errorf("ruoyi: update descendant ancestors: %w", err)
		}
	}
	return nil
}

func (s *Store) delDept(ctx context.Context, req *DeptGetReq) (*R, error) {
	var children int64
	const childQ = `SELECT COUNT(1) FROM sys_dept WHERE parent_id = ? AND del_flag = '0'`
	if err := s.db.QueryRowContext(ctx, childQ, req.DeptID).Scan(&children); err != nil {
		return nil, fmt.Errorf("ruoyi: count depts: %w", err)
	}
	if children > 0 {
		return &R{}, contract.NewError(contract.KindConflict, "", "存在下级部门,不允许删除")
	}
	var users int64
	const userQ = `SELECT COUNT(1) FROM sys_user WHERE dept_id = ? AND del_flag = '0'`
	if err := s.db.QueryRowContext(ctx, userQ, req.DeptID).Scan(&users); err != nil {
		return nil, fmt.Errorf("ruoyi: count dept users: %w", err)
	}
	if users > 0 {
		return &R{}, contract.NewError(contract.KindConflict, "", "部门存在用户,不允许删除")
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE sys_dept SET del_flag = '2' WHERE dept_id = ?`, req.DeptID); err != nil {
		return nil, fmt.Errorf("ruoyi: delete dept: %w", err)
	}
	return rc(), nil
}

// ---- 字典管理 ----

type DictTypeListReq struct {
	PageReq
	DictName string `json:"-" query:"dictName"`
	DictType string `json:"-" query:"dictType"`
	Status   string `json:"-" query:"status"`
}

func (s *Store) listDictTypes(ctx context.Context, req *DictTypeListReq) (*TableR[DictTypeR], error) {
	args := []any{}
	where := " WHERE 1=1" +
		clause("dict_name", req.DictName, &args) +
		clause("dict_type", req.DictType, &args) +
		clauseEq("status", req.Status, &args)
	var total int64
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(1) FROM sys_dict_type"+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("ruoyi: count dict types: %w", err)
	}
	args = append(args, req.PageSize, req.offset())
	rows, err := s.db.QueryContext(ctx,
		`SELECT dict_id, dict_name, dict_type, status, remark, create_time
		 FROM sys_dict_type`+where+` ORDER BY dict_id LIMIT ? OFFSET ?`, args...)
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

func (s *Store) addDictType(ctx context.Context, req *DictTypeBody) (*R, error) {
	var exists int64
	const q = `SELECT COUNT(1) FROM sys_dict_type WHERE dict_type = ?`
	if err := s.db.QueryRowContext(ctx, q, req.DictType).Scan(&exists); err != nil {
		return nil, fmt.Errorf("ruoyi: check dict type: %w", err)
	}
	if exists > 0 {
		return &R{}, contract.NewError(contract.KindConflict, "", "新增字典'"+req.DictName+"'失败，字典类型已存在")
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO sys_dict_type (dict_name, dict_type, status, create_by, create_time, remark) VALUES (?, ?, ?, ?, ?, ?)`,
		req.DictName, req.DictType, req.Status, userName(ctx), nowSeconds(), req.Remark); err != nil {
		return nil, fmt.Errorf("ruoyi: insert dict type: %w", err)
	}
	return rc(), nil
}

type DictTypeGetReq struct {
	DictID int64 `path:"dictId" validate:"required,min=1"`
}

func (s *Store) getDictType(ctx context.Context, req *DictTypeGetReq) (*DictTypeR, error) {
	var d DictTypeR
	err := s.db.QueryRowContext(ctx,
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

func (s *Store) editDictType(ctx context.Context, req *DictTypeBody) (*R, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var oldType string
	const q = `SELECT dict_type FROM sys_dict_type WHERE dict_id = ?`
	if err := tx.QueryRowContext(ctx, q, req.DictID).Scan(&oldType); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return &R{}, errDictNotFound
		}
		return nil, fmt.Errorf("ruoyi: load dict type: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE sys_dict_type SET dict_name = ?, dict_type = ?, status = ?,
			update_by = ?, update_time = ?, remark = ? WHERE dict_id = ?`,
		req.DictName, req.DictType, req.Status, userName(ctx), nowSeconds(), req.Remark, req.DictID); err != nil {
		return nil, fmt.Errorf("ruoyi: update dict type: %w", err)
	}
	if oldType != req.DictType {
		const cascadeQ = `UPDATE sys_dict_data SET dict_type = ? WHERE dict_type = ?`
		if _, err := tx.ExecContext(ctx, cascadeQ, req.DictType, oldType); err != nil {
			return nil, fmt.Errorf("ruoyi: cascade dict data: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("ruoyi: commit dict type: %w", err)
	}
	return rc(), nil
}

func (s *Store) delDictType(ctx context.Context, req *DictTypeGetReq) (*R, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var t string
	const q = `SELECT dict_type FROM sys_dict_type WHERE dict_id = ?`
	if err := tx.QueryRowContext(ctx, q, req.DictID).Scan(&t); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return &R{}, errDictNotFound
		}
		return nil, fmt.Errorf("ruoyi: load dict type: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sys_dict_data WHERE dict_type = ?`, t); err != nil {
		return nil, fmt.Errorf("ruoyi: delete dict data: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sys_dict_type WHERE dict_id = ?`, req.DictID); err != nil {
		return nil, fmt.Errorf("ruoyi: delete dict type: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("ruoyi: commit dict del: %w", err)
	}
	return rc(), nil
}

type DictDataListReq struct {
	DictType string `json:"-" path:"dictType" validate:"required,min=1"`
}

func (s *Store) listDictData(ctx context.Context, req *DictDataListReq) (*DataR[[]DictDataR], error) {
	args := []any{}
	where := " WHERE 1=1" + clauseEq("dict_type", req.DictType, &args)
	rows, err := s.db.QueryContext(ctx,
		`SELECT dict_code, dict_sort, dict_label, dict_value, dict_type, list_class, is_default, status, create_time
		 FROM sys_dict_data`+where+` ORDER BY dict_sort`, args...)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list dict data: %w", err)
	}
	defer rows.Close()
	list := []DictDataR{}
	for rows.Next() {
		var d DictDataR
		if err := rows.Scan(
			&d.DictCode, &d.DictSort, &d.DictLabel, &d.DictValue, &d.DictType,
			&d.ListClass, &d.IsDefault, &d.Status, &d.CreateTime,
		); err != nil {
			return nil, fmt.Errorf("ruoyi: scan dict data: %w", err)
		}
		list = append(list, d)
	}
	// RuoYi 前端下拉用 res.data 数组（任务要求 {code,msg,data} 形状）。
	return dataR(rowsOrEmpty(list)), rows.Err()
}

// ---- 参数管理 ----

type ConfigListReq struct {
	PageReq
	ConfigName string `json:"-" query:"configName"`
	ConfigKey  string `json:"-" query:"configKey"`
	ConfigType string `json:"-" query:"configType"`
}

func (s *Store) listConfigs(ctx context.Context, req *ConfigListReq) (*TableR[ConfigR], error) {
	args := []any{}
	where := " WHERE 1=1" +
		clause("config_name", req.ConfigName, &args) +
		clause("config_key", req.ConfigKey, &args) +
		clauseEq("config_type", req.ConfigType, &args)
	var total int64
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(1) FROM sys_config"+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("ruoyi: count configs: %w", err)
	}
	args = append(args, req.PageSize, req.offset())
	rows, err := s.db.QueryContext(ctx,
		`SELECT config_id, config_name, config_key, config_value, config_type, remark, create_time
		 FROM sys_config`+where+` ORDER BY config_id LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list configs: %w", err)
	}
	defer rows.Close()
	list := []ConfigR{}
	for rows.Next() {
		var cf ConfigR
		if err := rows.Scan(
			&cf.ConfigID, &cf.ConfigName, &cf.ConfigKey, &cf.ConfigValue,
			&cf.ConfigType, &cf.Remark, &cf.CreateTime,
		); err != nil {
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

func (s *Store) addConfig(ctx context.Context, req *ConfigBody) (*R, error) {
	var exists int64
	const q = `SELECT COUNT(1) FROM sys_config WHERE config_key = ?`
	if err := s.db.QueryRowContext(ctx, q, req.ConfigKey).Scan(&exists); err != nil {
		return nil, fmt.Errorf("ruoyi: check config key: %w", err)
	}
	if exists > 0 {
		return &R{}, contract.NewError(contract.KindConflict, "", "新增参数'"+req.ConfigName+"'失败，参数键名已存在")
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO sys_config (config_name, config_key, config_value, config_type, create_by, create_time, remark)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		req.ConfigName, req.ConfigKey, req.ConfigValue, req.ConfigType, userName(ctx), nowSeconds(), req.Remark); err != nil {
		return nil, fmt.Errorf("ruoyi: insert config: %w", err)
	}
	return rc(), nil
}

type ConfigGetReq struct {
	ConfigID int64 `path:"configId" validate:"required,min=1"`
}

func (s *Store) getConfig(ctx context.Context, req *ConfigGetReq) (*ConfigR, error) {
	var cf ConfigR
	err := s.db.QueryRowContext(ctx,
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
	ConfigKey string `path:"configKey" validate:"required,min=1,max=100"`
}

// ConfigValueResp configKey 查询响应（RuoYi：{code:200,msg,value}，code 为数字）。
type ConfigValueResp struct {
	Code  int    `json:"code"`
	Msg   string `json:"msg"`
	Value string `json:"value"`
}

func (s *Store) getConfigValue(ctx context.Context, req *ConfigKeyReq) (*ConfigValueResp, error) {
	var v string
	if err := s.db.QueryRowContext(ctx,
		`SELECT config_value FROM sys_config WHERE config_key = ?`, req.ConfigKey).Scan(&v); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errConfigNotFound
		}
		return nil, fmt.Errorf("ruoyi: get config value: %w", err)
	}
	return &ConfigValueResp{Code: 200, Msg: "操作成功", Value: v}, nil
}

func (s *Store) editConfig(ctx context.Context, req *ConfigBody) (*R, error) {
	if req.ConfigID <= 0 {
		return nil, contract.NewError(contract.KindInvalidArgument, "", "configId 必须为正整数")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE sys_config SET config_name = ?, config_key = ?, config_value = ?,
			config_type = ?, update_by = ?, update_time = ?, remark = ?
		 WHERE config_id = ?`,
		req.ConfigName, req.ConfigKey, req.ConfigValue, req.ConfigType, userName(ctx), nowSeconds(), req.Remark, req.ConfigID)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: update config: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return nil, fmt.Errorf("ruoyi: update config rows: %w", err)
	} else if n == 0 {
		return nil, errConfigNotFound
	}
	return rc(), nil
}

func (s *Store) delConfig(ctx context.Context, req *ConfigGetReq) (*R, error) {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sys_config WHERE config_id = ?`, req.ConfigID); err != nil {
		return nil, fmt.Errorf("ruoyi: delete config: %w", err)
	}
	return rc(), nil
}

// ---- 操作日志（查询 + 清空；写入走异步队列）----

type OperLogListReq struct {
	PageReq
	Title        string `json:"-" query:"title"`
	OperName     string `json:"-" query:"operName"`
	BusinessType string `json:"-" query:"businessType"`
}

func (s *Store) listOperLogs(ctx context.Context, req *OperLogListReq) (*TableR[OperLogR], error) {
	args := []any{}
	where := " WHERE 1=1" +
		clause("title", req.Title, &args) +
		clause("oper_name", req.OperName, &args) +
		clauseEq("business_type", req.BusinessType, &args)
	var total int64
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(1) FROM sys_oper_log"+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("ruoyi: count oper logs: %w", err)
	}
	args = append(args, req.PageSize, req.offset())
	rows, err := s.db.QueryContext(ctx,
		`SELECT oper_id, title, business_type, method, request_method, oper_name, oper_url, oper_ip, status, oper_time
		 FROM sys_oper_log`+where+` ORDER BY oper_id DESC LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list oper logs: %w", err)
	}
	defer rows.Close()
	list := []OperLogR{}
	for rows.Next() {
		var l OperLogR
		if err := rows.Scan(
			&l.OperID, &l.Title, &l.BusinessType, &l.Method, &l.RequestMethod,
			&l.OperName, &l.OperURL, &l.OperIP, &l.Status, &l.OperTime,
		); err != nil {
			return nil, fmt.Errorf("ruoyi: scan oper log: %w", err)
		}
		list = append(list, l)
	}
	return tableR(total, rowsOrEmpty(list)), rows.Err()
}

func (s *Store) cleanOperLogs(ctx context.Context, req *struct{}) (*R, error) {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sys_oper_log`); err != nil {
		return nil, fmt.Errorf("ruoyi: clean oper logs: %w", err)
	}
	return rc(), nil
}

// ---- 模块装配 ----

// wrap adapts a pointer-based RuoYi handler to httpx's value-based typed handler signature.
func wrap[Req, Resp any](fn func(context.Context, *Req) (*Resp, error)) func(context.Context, Req) (Resp, error) {
	return func(ctx context.Context, req Req) (Resp, error) {
		resp, err := fn(ctx, &req)
		if err != nil || resp == nil {
			var zero Resp
			return zero, err
		}
		return *resp, nil
	}
}

func wrapEmpty[Resp any](
	fn func(context.Context, *struct{}) (*Resp, error),
) func(context.Context, httpx.Empty) (Resp, error) {
	return func(ctx context.Context, _ httpx.Empty) (Resp, error) {
		resp, err := fn(ctx, nil)
		if err != nil || resp == nil {
			var zero Resp
			return zero, err
		}
		return *resp, nil
	}
}

// registerRoutes 把全部系统端点注册到 httpx.Server（显式 RequirePerm/RequireAuth/Public 鉴权策略）。
func (s *Store) registerRoutes(r *httpx.Server, auth *AuthService) {
	// 认证（公开）
	httpx.Post(r, "/login", auth.login, httpx.Public())
	httpx.Post(r, "/logout", auth.logout, httpx.RequireAuth())
	httpx.Get(r, "/getInfo", auth.getInfo, httpx.RequireAuth())

	// 用户管理
	httpx.Get(r, "/system/user/list", wrap(s.listUsers), httpx.RequirePerm("system:user:list"))
	httpx.Get(r, "/system/user/{userId}", wrap(s.getUser), httpx.RequirePerm("system:user:query"))
	httpx.Post(r, "/system/user", wrap(s.addUser), httpx.RequirePerm("system:user:add"))
	httpx.Put(r, "/system/user", wrap(s.editUser), httpx.RequirePerm("system:user:edit"))
	httpx.Delete(r, "/system/user/{userId}", wrap(s.delUser), httpx.RequirePerm("system:user:remove"))

	// 角色管理
	httpx.Get(r, "/system/role/list", wrap(s.listRoles), httpx.RequirePerm("system:role:list"))
	httpx.Get(r, "/system/role/{roleId}", wrap(s.getRole), httpx.RequirePerm("system:role:query"))
	httpx.Post(r, "/system/role", wrap(s.addRole), httpx.RequirePerm("system:role:add"))
	httpx.Put(r, "/system/role", wrap(s.editRole), httpx.RequirePerm("system:role:edit"))
	httpx.Delete(r, "/system/role/{roleId}", wrap(s.delRole), httpx.RequirePerm("system:role:remove"))

	// 菜单管理
	httpx.Get(r, "/system/menu/list", wrap(s.listMenus), httpx.RequirePerm("system:menu:list"))
	httpx.Get(r, "/system/menu/{menuId}", wrap(s.getMenu), httpx.RequirePerm("system:menu:query"))
	httpx.Post(r, "/system/menu", wrap(s.addMenu), httpx.RequirePerm("system:menu:add"))
	httpx.Put(r, "/system/menu", wrap(s.editMenu), httpx.RequirePerm("system:menu:edit"))
	httpx.Delete(r, "/system/menu/{menuId}", wrap(s.delMenu), httpx.RequirePerm("system:menu:remove"))

	// 部门管理
	httpx.Get(r, "/system/dept/list", wrap(s.listDepts), httpx.RequirePerm("system:dept:list"))
	httpx.Get(r, "/system/dept/{deptId}", wrap(s.getDept), httpx.RequirePerm("system:dept:query"))
	httpx.Post(r, "/system/dept", wrap(s.addDept), httpx.RequirePerm("system:dept:add"))
	httpx.Put(r, "/system/dept", wrap(s.editDept), httpx.RequirePerm("system:dept:edit"))
	httpx.Delete(r, "/system/dept/{deptId}", wrap(s.delDept), httpx.RequirePerm("system:dept:remove"))

	// 字典管理
	httpx.Get(r, "/system/dict/type/list", wrap(s.listDictTypes), httpx.RequirePerm("system:dict:list"))
	httpx.Get(r, "/system/dict/type/{dictId}", wrap(s.getDictType), httpx.RequirePerm("system:dict:query"))
	httpx.Post(r, "/system/dict/type", wrap(s.addDictType), httpx.RequirePerm("system:dict:add"))
	httpx.Put(r, "/system/dict/type", wrap(s.editDictType), httpx.RequirePerm("system:dict:edit"))
	httpx.Delete(r, "/system/dict/type/{dictId}", wrap(s.delDictType), httpx.RequirePerm("system:dict:remove"))
	httpx.Get(r, "/system/dict/data/type/{dictType}", wrap(s.listDictData), httpx.RequirePerm("system:dict:query"))

	// 参数管理
	httpx.Get(r, "/system/config/list", wrap(s.listConfigs), httpx.RequirePerm("system:config:list"))
	httpx.Get(r, "/system/config/{configId}", wrap(s.getConfig), httpx.RequirePerm("system:config:query"))
	httpx.Get(r, "/system/config/configKey/{configKey}", wrap(s.getConfigValue), httpx.RequirePerm("system:config:query"))
	httpx.Post(r, "/system/config", wrap(s.addConfig), httpx.RequirePerm("system:config:add"))
	httpx.Put(r, "/system/config", wrap(s.editConfig), httpx.RequirePerm("system:config:edit"))
	httpx.Delete(r, "/system/config/{configId}", wrap(s.delConfig), httpx.RequirePerm("system:config:remove"))

	// 操作日志（查询走管理端权限，写入异步）
	httpx.Get(r, "/monitor/operlog/list", wrap(s.listOperLogs), httpx.RequirePerm("monitor:operlog:list"))
	httpx.Delete(r, "/monitor/operlog/clean", wrapEmpty(s.cleanOperLogs), httpx.RequirePerm("monitor:operlog:remove"))
	httpx.Delete(r, "/monitor/operlog/{operIds}", wrap(s.delOperLogs), httpx.RequirePerm("monitor:operlog:remove"))

	// 登录日志（解锁为独立 perm；unlock 前端走 GET /monitor/logininfor/unlock/{userName}）
	httpx.Get(r, "/monitor/logininfor/list", s.listLogininfors, httpx.RequirePerm("monitor:logininfor:list"))
	httpx.Delete(r, "/monitor/logininfor/clean", s.cleanLogininfors, httpx.RequirePerm("monitor:logininfor:remove"))
	httpx.Get(
		r, "/monitor/logininfor/unlock/{userName}", s.unlockLogininfor,
		httpx.RequirePerm("monitor:logininfor:unlock"),
	)
	httpx.Delete(r, "/monitor/logininfor/{infoIds}", s.delLogininfors, httpx.RequirePerm("monitor:logininfor:remove"))

	// ---- 官方前端（ruoyi-ui v3.9.2）必需的补充端点 ----
	httpx.Get(r, "/captchaImage", wrapEmpty(auth.captchaImage), httpx.Public())
	httpx.Get(r, "/getRouters", wrapEmpty(auth.getRouters), httpx.RequireAuth())
	httpx.Get(r, "/system/user/{$}", wrapEmpty(s.userBlank), httpx.RequireAuth())
	httpx.Get(r, "/system/user/deptTree", wrapEmpty(s.deptTreeSelect), httpx.RequireAuth())
	httpx.Put(r, "/system/user/changeStatus", wrap(s.changeUserStatus), httpx.RequirePerm("system:user:edit"))
	httpx.Put(r, "/system/user/resetPwd", wrap(s.resetUserPwd), httpx.RequirePerm("system:user:resetPwd"))
	httpx.Get(r, "/system/user/authRole/{userId}", wrap(s.userAuthRole), httpx.RequirePerm("system:user:query"))
	httpx.Put(r, "/system/user/authRole", wrap(s.insertUserAuthRole), httpx.RequirePerm("system:user:edit"))
	httpx.Get(r, "/system/user/profile", wrapEmpty(s.getProfile), httpx.RequireAuth())
	httpx.Put(r, "/system/user/profile", wrap(s.editProfile), httpx.RequireAuth())
	httpx.Put(r, "/system/user/profile/updatePwd", wrap(s.updateProfilePwd), httpx.RequireAuth())
	httpx.Get(r, "/system/role/authUser/allocatedList", wrap(s.allocatedUsers), httpx.RequirePerm("system:role:list"))
	httpx.Get(r, "/system/role/authUser/unallocatedList", wrap(s.unallocatedUsers), httpx.RequirePerm("system:role:list"))
	httpx.Put(r, "/system/role/authUser/cancel", wrap(s.cancelAuthUser), httpx.RequirePerm("system:role:edit"))
	httpx.Put(r, "/system/role/authUser/cancelAll", wrap(s.cancelAuthUserAll), httpx.RequirePerm("system:role:edit"))
	httpx.Put(r, "/system/role/authUser/selectAll", wrap(s.selectAllAuthUser), httpx.RequirePerm("system:role:edit"))
	httpx.Put(r, "/system/role/changeStatus", wrap(s.changeRoleStatus), httpx.RequirePerm("system:role:edit"))
	httpx.Put(r, "/system/role/dataScope", wrap(s.roleDataScope), httpx.RequirePerm("system:role:edit"))
	httpx.Get(r, "/system/role/deptTree/{roleId}", wrap(s.roleDeptTree), httpx.RequirePerm("system:role:query"))
	httpx.Get(r, "/system/menu/treeselect", wrapEmpty(s.menuTreeSelect), httpx.RequireAuth())
	httpx.Get(
		r, "/system/menu/roleMenuTreeselect/{roleId}", wrap(s.roleMenuTreeSelect),
		httpx.RequirePerm("system:role:query"),
	)
	httpx.Put(r, "/system/menu/updateSort", wrap(s.updateMenuSort), httpx.RequirePerm("system:menu:edit"))
	httpx.Get(r, "/system/dept/treeselect", wrapEmpty(s.deptTreeSelect), httpx.RequireAuth())
	httpx.Get(r, "/system/dept/list/exclude/{deptId}", wrap(s.listDeptsExclude), httpx.RequirePerm("system:dept:list"))
	httpx.Put(r, "/system/dept/updateSort", wrap(s.updateDeptSort), httpx.RequirePerm("system:dept:edit"))
	httpx.Get(r, "/system/dict/type/optionselect", wrapEmpty(s.dictTypeOptionSelect), httpx.RequireAuth())
	httpx.Delete(
		r, "/system/dict/type/refreshCache", wrapEmpty(s.refreshDictCache),
		httpx.RequirePerm("system:dict:remove"),
	)
	httpx.Get(r, "/system/dict/data/list", wrap(s.listDictDataPaged), httpx.RequirePerm("system:dict:list"))
	httpx.Get(r, "/system/dict/data/{dictCode}", wrap(s.getDictData), httpx.RequirePerm("system:dict:query"))
	httpx.Post(r, "/system/dict/data", wrap(s.addDictData), httpx.RequirePerm("system:dict:add"))
	httpx.Put(r, "/system/dict/data", wrap(s.editDictData), httpx.RequirePerm("system:dict:edit"))
	httpx.Delete(r, "/system/dict/data/{dictCode}", wrap(s.delDictData), httpx.RequirePerm("system:dict:remove"))
	httpx.Delete(
		r, "/system/config/refreshCache", wrapEmpty(s.refreshConfigCache),
		httpx.RequirePerm("system:config:remove"),
	)
	httpx.Get(r, "/system/post/list", wrap(s.listPosts), httpx.RequirePerm("system:post:list"))
	httpx.Get(r, "/system/post/{postId}", wrap(s.getPost), httpx.RequirePerm("system:post:query"))
	httpx.Post(r, "/system/post", wrap(s.addPost), httpx.RequirePerm("system:post:add"))
	httpx.Put(r, "/system/post", wrap(s.editPost), httpx.RequirePerm("system:post:edit"))
	httpx.Delete(r, "/system/post/{postId}", wrap(s.delPost), httpx.RequirePerm("system:post:remove"))
	httpx.Get(r, "/system/notice/list", wrap(s.listNotices), httpx.RequirePerm("system:notice:list"))
	httpx.Get(r, "/system/notice/{noticeId}", wrap(s.getNotice), httpx.RequirePerm("system:notice:query"))
	httpx.Post(r, "/system/notice", wrap(s.addNotice), httpx.RequirePerm("system:notice:add"))
	httpx.Put(r, "/system/notice", wrap(s.editNotice), httpx.RequirePerm("system:notice:edit"))
	httpx.Delete(r, "/system/notice/{noticeId}", wrap(s.delNotice), httpx.RequirePerm("system:notice:remove"))
}
