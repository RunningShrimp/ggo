package main

// frontend.go —— RuoYi-Vue 官方前端（ruoyi-ui v3.9.2）登录与系统管理页面必需的补充端点。
// 端点与响应形状逐字段对照 /tmp/ruoyi-ui/src/api/** 与对应 .vue 调用点核实：
//   - request.js 拦截器把整个信封返回给调用方，因此 code/msg 之外的顶层附加字段
//     （posts/roles/postIds/roleIds、menus/checkedKeys、user/roles、captchaEnabled）
//     都是响应顶层的兄弟键，不是嵌在 data 里。
//   - 所有新端点均显式声明 auth policy（AGENTS.md 硬规则）。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/kit/data/sqltx"
)

// ---- 新增业务哨兵错误（映射见 errorMapper）----

var (
	errNoticeNotFound   = errors.New("ruoyi: 公告不存在")
	errDictDataNotFound = errors.New("ruoyi: 字典数据不存在")
	errPostAssigned     = errors.New("ruoyi: 岗位已分配给用户，不能删除")
)

// ---- Store 复用查询：全量岗位 / 角色 / 用户的角色与岗位 ID ----

func (s *Store) listAllPosts(ctx context.Context) ([]PostR, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT post_id, post_code, post_name, post_sort, status, remark FROM sys_post ORDER BY post_sort`)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list posts: %w", err)
	}
	defer rows.Close()
	list := []PostR{}
	for rows.Next() {
		var p PostR
		if err := rows.Scan(&p.PostID, &p.PostCode, &p.PostName, &p.PostSort, &p.Status, &p.Remark); err != nil {
			return nil, fmt.Errorf("ruoyi: scan post: %w", err)
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

func (s *Store) listAllRoles(ctx context.Context) ([]RoleR, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT role_id, role_name, role_key, role_sort, data_scope, status, remark
		 FROM sys_role WHERE del_flag = '0' ORDER BY role_sort`)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list roles: %w", err)
	}
	defer rows.Close()
	list := []RoleR{}
	for rows.Next() {
		var r RoleR
		if err := rows.Scan(&r.RoleID, &r.RoleName, &r.RoleKey, &r.RoleSort, &r.DataScope, &r.Status, &r.Remark); err != nil {
			return nil, fmt.Errorf("ruoyi: scan role: %w", err)
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

func (s *Store) userRoleIDs(ctx context.Context, userID int64) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT role_id FROM sys_user_role WHERE user_id = ?`, userID)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: user roles: %w", err)
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("ruoyi: scan user role: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) userPostIDs(ctx context.Context, userID int64) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT post_id FROM sys_user_post WHERE user_id = ?`, userID)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: user posts: %w", err)
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("ruoyi: scan user post: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ---- 验证码：禁用验证码是官方前端的最简合法路径 ----

// CaptchaResp GET /captchaImage 响应；captchaEnabled=false 时前端跳过验证码输入。
type CaptchaResp struct {
	Code           int    `json:"code"`
	Msg            string `json:"msg"`
	CaptchaEnabled bool   `json:"captchaEnabled"`
	UUID           string `json:"uuid"`
}

func (s *AuthService) captchaImage(ctx context.Context, _ *struct{}) (*CaptchaResp, error) {
	return &CaptchaResp{Code: 200, Msg: "操作成功", CaptchaEnabled: false}, nil
}

// ---- 动态路由：GET /getRouters（permission.js 组侧栏）----

// RouterMeta 对齐前端 meta{title,icon,noCache,link}；link 为 null（无外链）。
type RouterMeta struct {
	Title   string  `json:"title"`
	Icon    string  `json:"icon"`
	NoCache bool    `json:"noCache"`
	Link    *string `json:"link"`
}

// RouteNode 对齐 filterAsyncRouter 消费的字段集合。
type RouteNode struct {
	Name       string      `json:"name,omitempty"`
	Path       string      `json:"path"`
	Hidden     bool        `json:"hidden,omitempty"`
	Redirect   string      `json:"redirect,omitempty"`
	Component  string      `json:"component,omitempty"`
	AlwaysShow bool        `json:"alwaysShow,omitempty"`
	Meta       *RouterMeta `json:"meta,omitempty"`
	Children   []RouteNode `json:"children,omitempty"`
}

// RoutersResp GET /getRouters 响应；data 必为数组（前端直接 JSON 深拷贝 res.data）。
type RoutersResp struct {
	Code int         `json:"code"`
	Msg  string      `json:"msg"`
	Data []RouteNode `json:"data"`
}

// menuRow 组树用的菜单行（仅 M/C，status=0）。
type menuRow struct {
	ID        int64
	Name      string
	ParentID  int64
	OrderNum  int64
	Path      string
	Component string
	Type      string // M / C
	Visible   string
	Icon      string
	IsCache   int64
}

const menuCols = `menu_id, menu_name, parent_id, order_num, path, component, menu_type, visible, icon, is_cache`

const menuColsM = `m.menu_id, m.menu_name, m.parent_id, m.order_num, m.path,
	m.component, m.menu_type, m.visible, m.icon, m.is_cache`

func scanMenuRow(rows *sql.Rows) (menuRow, error) {
	var m menuRow
	err := rows.Scan(
		&m.ID, &m.Name, &m.ParentID, &m.OrderNum, &m.Path,
		&m.Component, &m.Type, &m.Visible, &m.Icon, &m.IsCache,
	)
	return m, err
}

// menusForUser 返回当前用户可见的目录/菜单；持有启用且未删除的 admin 角色取全量，
// 其余按启用且未删除的 sys_role 与 sys_role_menu 取去重授权菜单。
func (s *AuthService) menusForUser(ctx context.Context, userID int64) ([]menuRow, error) {
	isAdmin, err := queryInt64(ctx, s.db,
		`SELECT COUNT(1) FROM sys_user_role ur JOIN sys_role r ON r.role_id = ur.role_id
		 WHERE ur.user_id = ? AND r.role_key = 'admin' AND r.status = '0' AND r.del_flag = '0'`, userID)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: check admin menus: %w", err)
	}
	var rows *sql.Rows
	if isAdmin > 0 {
		rows, err = s.db.QueryContext(ctx,
			`SELECT `+menuCols+` FROM sys_menu WHERE status = '0' AND menu_type IN ('M','C') ORDER BY parent_id, order_num`)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT DISTINCT `+menuColsM+` FROM sys_menu m
			 JOIN sys_role_menu rm ON m.menu_id = rm.menu_id
			 JOIN sys_user_role ur ON rm.role_id = ur.role_id
			 JOIN sys_role r ON r.role_id = ur.role_id
			 WHERE ur.user_id = ? AND r.status = '0' AND r.del_flag = '0' AND m.status = '0' AND m.menu_type IN ('M','C')
			 ORDER BY m.parent_id, m.order_num`, userID)
	}
	if err != nil {
		return nil, fmt.Errorf("ruoyi: user menus: %w", err)
	}
	defer rows.Close()
	list := []menuRow{}
	for rows.Next() {
		m, err := scanMenuRow(rows)
		if err != nil {
			return nil, fmt.Errorf("ruoyi: scan user menu: %w", err)
		}
		list = append(list, m)
	}
	return list, rows.Err()
}

// routeName 对齐 RuoYi getRouteName：path 首字母大写。
func routeName(path string) string {
	if path == "" {
		return ""
	}
	return strings.ToUpper(path[:1]) + path[1:]
}

func toRouteNode(m menuRow, children []RouteNode) RouteNode {
	node := RouteNode{
		Name:     routeName(m.Path),
		Path:     m.Path,
		Hidden:   m.Visible == "1",
		Children: children,
		Meta: &RouterMeta{
			Title:   m.Name,
			Icon:    m.Icon,
			NoCache: m.IsCache == 1,
		},
	}
	if m.Type == "M" {
		// 目录：路径加前导斜杠、组件 Layout、有子节点时 alwaysShow + redirect
		node.Path = "/" + m.Path
		node.Component = "Layout"
		if len(children) > 0 {
			node.Redirect = "noRedirect"
			node.AlwaysShow = true
		}
	} else {
		node.Component = m.Component
	}
	return node
}

func (s *AuthService) getRouters(ctx context.Context, _ *struct{}) (*RoutersResp, error) {
	userID, err := strconv.ParseInt(userName(ctx), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: parse user id: %w", err)
	}
	menus, err := s.menusForUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	byParent := map[int64][]menuRow{}
	for _, m := range menus {
		byParent[m.ParentID] = append(byParent[m.ParentID], m)
	}
	var build func(parent int64) []RouteNode
	build = func(parent int64) []RouteNode {
		nodes := []RouteNode{}
		for _, m := range byParent[parent] {
			nodes = append(nodes, toRouteNode(m, build(m.ID)))
		}
		return nodes
	}
	return &RoutersResp{Code: 200, Msg: "操作成功", Data: build(0)}, nil
}

// ---- 部门 / 菜单树（下拉树、角色授权树）----

// TreeSelectResp {code,msg,data:树}（user 页 deptTreeSelect、menu/dept 页 treeselect）。
type TreeSelectResp struct {
	Code int         `json:"code"`
	Msg  string      `json:"msg"`
	Data []*TreeNode `json:"data"`
}

// MenuTreeResp 角色菜单授权树：{code,msg,menus,checkedKeys}（role.vue 顶层取值）。
type MenuTreeResp struct {
	Code        int         `json:"code"`
	Msg         string      `json:"msg"`
	Menus       []*TreeNode `json:"menus"`
	CheckedKeys []int64     `json:"checkedKeys"`
}

// userBlank 复刻 SysUserController.getInfo 空参分支：返回空 UserVo 及全量岗位/角色选项。
func (s *Store) userBlank(ctx context.Context, _ *struct{}) (*UserGetResp, error) {
	posts, err := s.listAllPosts(ctx)
	if err != nil {
		return nil, err
	}
	roles, err := s.listAllRoles(ctx)
	if err != nil {
		return nil, err
	}
	return &UserGetResp{
		Code:    200,
		Msg:     "操作成功",
		Data:    &SysUser{},
		Posts:   posts,
		Roles:   roles,
		PostIDs: []int64{},
		RoleIDs: []int64{},
	}, nil
}

func (s *Store) deptTreeSelect(ctx context.Context, _ *struct{}) (*TreeSelectResp, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT dept_id, dept_name, parent_id FROM sys_dept
		 WHERE del_flag = '0' AND status = '0' ORDER BY parent_id, order_num`)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: dept tree: %w", err)
	}
	defer rows.Close()
	tree, err := collectDeptTree(rows)
	if err != nil {
		return nil, err
	}
	return &TreeSelectResp{Code: 200, Msg: "操作成功", Data: tree}, nil
}

func (s *Store) menuTreeSelect(ctx context.Context, _ *struct{}) (*TreeSelectResp, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT menu_id, menu_name, parent_id FROM sys_menu
		 WHERE status = '0' AND menu_type IN ('M','C') ORDER BY parent_id, order_num`)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: menu tree: %w", err)
	}
	defer rows.Close()
	tree, err := collectMenuTree(rows)
	if err != nil {
		return nil, err
	}
	return &TreeSelectResp{Code: 200, Msg: "操作成功", Data: tree}, nil
}

func collectMenuTree(rows *sql.Rows) ([]*TreeNode, error) {
	type row struct {
		id, parent int64
		name       string
	}
	all := []row{}
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.name, &r.parent); err != nil {
			return nil, fmt.Errorf("ruoyi: scan menu tree: %w", err)
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ruoyi: menu tree rows: %w", err)
	}
	byID := map[int64]*TreeNode{}
	nodes := []*TreeNode{}
	for _, r := range all {
		n := &TreeNode{ID: r.id, Label: r.name}
		byID[r.id] = n
		nodes = append(nodes, n)
	}
	parents := map[int64]int64{}
	for _, r := range all {
		parents[r.id] = r.parent
	}
	roots := []*TreeNode{}
	for _, n := range nodes {
		parentID := parents[n.ID]
		if parentID == 0 {
			roots = append(roots, n)
		} else if p, ok := byID[parentID]; ok && p != n {
			p.Children = append(p.Children, n)
		}
	}
	return roots, nil
}

// RoleIDPathReq {roleId} 路径参数。
type RoleIDPathReq struct {
	RoleID int64 `path:"roleId" validate:"required,min=1"`
}

func (s *Store) roleMenuTreeSelect(ctx context.Context, req *RoleIDPathReq) (*MenuTreeResp, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT menu_id, menu_name, parent_id FROM sys_menu
		 WHERE status = '0' AND menu_type IN ('M','C','F') ORDER BY parent_id, order_num`)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: role menu tree: %w", err)
	}
	defer rows.Close()
	tree, err := collectMenuTree(rows)
	if err != nil {
		return nil, err
	}
	assigned, err := s.roleMenuIDs(ctx, req.RoleID)
	if err != nil {
		return nil, err
	}
	assignedSet := map[int64]bool{}
	for _, id := range assigned {
		assignedSet[id] = true
	}
	// 已分配 id 中排除「仍是其它已分配节点父节点」的目录（RuoYi selectMenuListByRoleId 过滤逻辑）
	isAssignedParent := map[int64]bool{}
	for _, id := range assigned {
		if assignedSet[parentOfMenu(tree, id)] {
			isAssignedParent[parentOfMenu(tree, id)] = true
		}
	}
	checked := []int64{}
	for _, id := range assigned {
		if !isAssignedParent[id] {
			checked = append(checked, id)
		}
	}
	return &MenuTreeResp{Code: 200, Msg: "操作成功", Menus: tree, CheckedKeys: checked}, nil
}

// roleMenuIDs 角色已授权菜单 id（含 F 按钮）。
func (s *Store) roleMenuIDs(ctx context.Context, roleID int64) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT menu_id FROM sys_role_menu WHERE role_id = ?`, roleID)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: role menus: %w", err)
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("ruoyi: scan role menu: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// parentOfMenu 在全量树里找 id 的父 id（找不到返回 0）。
func parentOfMenu(tree []*TreeNode, id int64) int64 {
	var walk func(nodes []*TreeNode, parent int64) (int64, bool)
	walk = func(nodes []*TreeNode, parent int64) (int64, bool) {
		for _, n := range nodes {
			if n.ID == id {
				return parent, true
			}
			if p, ok := walk(n.Children, n.ID); ok {
				return p, true
			}
		}
		return 0, false
	}
	p, _ := walk(tree, 0)
	return p
}

func (s *Store) roleDeptTree(ctx context.Context, req *RoleIDPathReq) (*MenuTreeResp, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT dept_id, dept_name, parent_id FROM sys_dept
		 WHERE del_flag = '0' AND status = '0' ORDER BY parent_id, order_num`)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: role dept tree: %w", err)
	}
	defer rows.Close()
	tree, err := collectDeptTree(rows)
	if err != nil {
		return nil, err
	}
	// 数据权限为「自定义(2)」的角色才有勾选部门
	var scope string
	if err := s.db.QueryRowContext(ctx,
		`SELECT data_scope FROM sys_role WHERE role_id = ? AND del_flag = '0'`, req.RoleID).Scan(&scope); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errRoleNotFound
		}
		return nil, fmt.Errorf("ruoyi: role data scope: %w", err)
	}
	checked := []int64{}
	if scope == "2" {
		rows2, err := s.db.QueryContext(ctx,
			`SELECT dept_id FROM sys_role_dept WHERE role_id = ?`, req.RoleID)
		if err != nil {
			return nil, fmt.Errorf("ruoyi: role depts: %w", err)
		}
		defer rows2.Close()
		for rows2.Next() {
			var id int64
			if err := rows2.Scan(&id); err != nil {
				return nil, fmt.Errorf("ruoyi: scan role dept: %w", err)
			}
			checked = append(checked, id)
		}
		if err := rows2.Err(); err != nil {
			return nil, fmt.Errorf("ruoyi: role dept rows: %w", err)
		}
	}
	return &MenuTreeResp{Code: 200, Msg: "操作成功", Menus: tree, CheckedKeys: checked}, nil
}

func collectDeptTree(rows *sql.Rows) ([]*TreeNode, error) {
	type row struct {
		id, parent int64
		name       string
	}
	all := []row{}
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.name, &r.parent); err != nil {
			return nil, fmt.Errorf("ruoyi: scan dept tree row: %w", err)
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ruoyi: dept tree rows: %w", err)
	}
	byID := map[int64]*TreeNode{}
	nodes := []*TreeNode{}
	parents := map[int64]int64{}
	for _, r := range all {
		byID[r.id] = &TreeNode{ID: r.id, Label: r.name}
		nodes = append(nodes, byID[r.id])
		parents[r.id] = r.parent
	}
	roots := []*TreeNode{}
	for _, n := range nodes {
		parentID := parents[n.ID]
		if parentID == 0 {
			roots = append(roots, n)
		} else if p, ok := byID[parentID]; ok && p != n {
			p.Children = append(p.Children, n)
		}
	}
	return roots, nil
}

// ---- 部门列表（排除自身及子孙，dept 编辑对话框）----

func (s *Store) listDeptsExclude(ctx context.Context, req *struct {
	DeptID int64 `path:"deptId" validate:"required,min=1"`
}) (*DataR[[]DeptR], error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT dept_id, parent_id, ancestors, dept_name, order_num, leader, status, create_time
		 FROM sys_dept
		 WHERE del_flag = '0' AND dept_id != ? AND (',' || ancestors || ',') NOT LIKE '%,' || ? || ',%'
		 ORDER BY parent_id, order_num`, req.DeptID, req.DeptID)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: exclude depts: %w", err)
	}
	defer rows.Close()
	list := []DeptR{}
	for rows.Next() {
		var d DeptR
		if err := rows.Scan(
			&d.DeptID, &d.ParentID, &d.Ancestors, &d.DeptName,
			&d.OrderNum, &d.Leader, &d.Status, &d.CreateTime,
		); err != nil {
			return nil, fmt.Errorf("ruoyi: scan exclude dept: %w", err)
		}
		list = append(list, d)
	}
	return dataR(rowsOrEmpty(list)), rows.Err()
}

// ---- 用户：状态变更 / 重置密码 / 授权角色 ----

// UserStatusReq PUT /system/user/changeStatus?userId=&status=
type UserStatusReq struct {
	UserID int64  `json:"userId" validate:"required,min=1"`
	Status string `json:"status" validate:"required,oneof=0|1"`
}

func (s *Store) changeUserStatus(ctx context.Context, req *UserStatusReq) (*R, error) {
	if req.UserID == 1 {
		return nil, errAdminProtected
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
		if _, err := exec.ExecContext(txCtx,
			`UPDATE sys_user SET status = ?, update_by = ?, update_time = ? WHERE user_id = ? AND del_flag = '0'`,
			req.Status, userName(txCtx), nowSeconds(), req.UserID); err != nil {
			return fmt.Errorf("ruoyi: change user status: %w", err)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return rc(), nil
}

// UserResetPwdReq PUT /system/user/resetPwd?userId=&password=
type UserResetPwdReq struct {
	UserID   int64  `json:"userId" validate:"required,min=1"`
	Password string `json:"password" validate:"required,min=5,max=20"`
}

func (s *Store) resetUserPwd(ctx context.Context, req *UserResetPwdReq) (*R, error) {
	if req.UserID == 1 {
		return nil, errAdminProtected
	}
	// Hash password outside the DB transaction to avoid holding locks during bcrypt.
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: hash password: %w", err)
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
		if _, err := exec.ExecContext(txCtx,
			`UPDATE sys_user SET password = ?, update_by = ?, update_time = ? WHERE user_id = ? AND del_flag = '0'`,
			string(hash), userName(txCtx), nowSeconds(), req.UserID); err != nil {
			return fmt.Errorf("ruoyi: reset password: %w", err)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return rc(), nil
}

// AuthRoleR 用户授权角色行；flag=true 表示已分配（authRole.vue 勾选预选）。
type AuthRoleR struct {
	RoleID    int64  `json:"roleId"`
	RoleName  string `json:"roleName"`
	RoleKey   string `json:"roleKey"`
	DataScope string `json:"dataScope"`
	Flag      bool   `json:"flag"`
}

// UserAuthRoleResp GET /system/user/authRole/{userId}：顶层 user + roles（前端顶层取值）。
type UserAuthRoleResp struct {
	Code  int         `json:"code"`
	Msg   string      `json:"msg"`
	User  *SysUser    `json:"user"`
	Roles []AuthRoleR `json:"roles"`
}

func (s *Store) userAuthRole(ctx context.Context, req *struct {
	UserID int64 `path:"userId" validate:"required,min=1"`
}) (*UserAuthRoleResp, error) {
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
		return nil, fmt.Errorf("ruoyi: auth role user: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT r.role_id, r.role_name, r.role_key, r.data_scope,
		        EXISTS(SELECT 1 FROM sys_user_role ur WHERE ur.user_id = ? AND ur.role_id = r.role_id) AS flag
		 FROM sys_role r WHERE r.del_flag = '0' AND r.status = '0' ORDER BY r.role_sort`, req.UserID)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: auth roles: %w", err)
	}
	defer rows.Close()
	roles := []AuthRoleR{}
	for rows.Next() {
		var r AuthRoleR
		if err := rows.Scan(&r.RoleID, &r.RoleName, &r.RoleKey, &r.DataScope, &r.Flag); err != nil {
			return nil, fmt.Errorf("ruoyi: scan auth role: %w", err)
		}
		roles = append(roles, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ruoyi: auth role rows: %w", err)
	}
	return &UserAuthRoleResp{Code: 200, Msg: "操作成功", User: &u, Roles: roles}, nil
}

// InsertAuthRoleReq PUT /system/user/authRole?userId=&roleIds=1,2（查询参数）。
type InsertAuthRoleReq struct {
	UserID  int64  `query:"userId" validate:"required,min=1"`
	RoleIDs string `query:"roleIds" validate:"required,min=1"`
}

// isSuperAdmin 判断当前已认证主体是否为内置超级管理员（user_id==1 或持有 admin 角色）。
func isSuperAdmin(ctx context.Context) bool {
	p, ok := contract.PrincipalFromContext(ctx)
	if !ok {
		return false
	}
	return p.Subject == "1" || p.HasRole("admin")
}

// isTargetAdminUser 判断目标用户是否为内置超管或持有未删除的 admin 角色。
func (s *Store) isTargetAdminUser(ctx context.Context, exec sqltx.DBTX, targetUserID int64) (bool, error) {
	if targetUserID == 1 {
		return true, nil
	}
	var n int64
	if err := exec.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM sys_user_role ur JOIN sys_role r ON r.role_id = ur.role_id
		 WHERE ur.user_id = ? AND r.role_key = 'admin' AND r.del_flag = '0'`,
		targetUserID).Scan(&n); err != nil {
		return false, fmt.Errorf("ruoyi: check target admin user: %w", err)
	}
	return n > 0, nil
}

func (s *Store) insertUserAuthRole(ctx context.Context, req *InsertAuthRoleReq) (*R, error) {
	if req.UserID == 1 {
		return nil, errAdminProtected
	}
	ids, err := splitInt64s(req.RoleIDs)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: parse roleIds: %w", err)
	}
	if err := s.checkAssignRolesAllowed(ctx, ids); err != nil {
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
		if _, err := exec.ExecContext(txCtx, `DELETE FROM sys_user_role WHERE user_id = ?`, req.UserID); err != nil {
			return fmt.Errorf("ruoyi: clear user roles: %w", err)
		}
		for _, id := range ids {
			if _, err := exec.ExecContext(txCtx,
				`INSERT OR IGNORE INTO sys_user_role (user_id, role_id) VALUES (?, ?)`, req.UserID, id); err != nil {
				return fmt.Errorf("ruoyi: insert user role: %w", err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return rc(), nil
}

// ---- 个人中心：profile 查询 / 修改 / 改密 ----

// ProfileResp GET /system/user/profile：data 用户 + roleGroup 映射 + postGroup 顿号串。
type ProfileResp struct {
	Code      int               `json:"code"`
	Msg       string            `json:"msg"`
	Data      *SysUser          `json:"data"`
	RoleGroup map[string]string `json:"roleGroup"`
	PostGroup string            `json:"postGroup"`
}

func (s *Store) getProfile(ctx context.Context, _ *struct{}) (*ProfileResp, error) {
	userID, err := strconv.ParseInt(userName(ctx), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: parse user id: %w", err)
	}
	var u SysUser
	err = s.db.QueryRowContext(ctx,
		`SELECT user_id, dept_id, user_name, nick_name, email, phonenumber, sex, status, create_time, remark
		 FROM sys_user WHERE user_id = ? AND del_flag = '0'`, userID).
		Scan(
			&u.UserID, &u.DeptID, &u.UserName, &u.NickName, &u.Email,
			&u.Phonenumber, &u.Sex, &u.Status, &u.CreateTime, &u.Remark,
		)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errUserNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("ruoyi: get profile: %w", err)
	}
	roleGroup, err := s.loadProfileRoles(ctx, userID)
	if err != nil {
		return nil, err
	}
	names, err := s.loadProfilePosts(ctx, userID)
	if err != nil {
		return nil, err
	}
	return &ProfileResp{Code: 200, Msg: "操作成功", Data: &u, RoleGroup: roleGroup, PostGroup: strings.Join(names, "、")}, nil
}

func (s *Store) loadProfileRoles(ctx context.Context, userID int64) (map[string]string, error) {
	rrows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT r.role_key, r.role_name FROM sys_role r
		 JOIN sys_user_role ur ON r.role_id = ur.role_id
		 WHERE ur.user_id = ? AND r.status = '0' AND r.del_flag = '0'`, userID)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: profile roles: %w", err)
	}
	defer rrows.Close()
	roleGroup := map[string]string{}
	for rrows.Next() {
		var key, name string
		if err := rrows.Scan(&key, &name); err != nil {
			return nil, fmt.Errorf("ruoyi: scan profile role: %w", err)
		}
		roleGroup[key] = name
	}
	if err := rrows.Err(); err != nil {
		return nil, fmt.Errorf("ruoyi: profile role rows: %w", err)
	}
	return roleGroup, nil
}

func (s *Store) loadProfilePosts(ctx context.Context, userID int64) ([]string, error) {
	prows, err := s.db.QueryContext(ctx,
		`SELECT p.post_name FROM sys_post p
		 JOIN sys_user_post up ON p.post_id = up.post_id
		 WHERE up.user_id = ? ORDER BY p.post_sort`, userID)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: profile posts: %w", err)
	}
	defer prows.Close()
	names := []string{}
	for prows.Next() {
		var name string
		if err := prows.Scan(&name); err != nil {
			return nil, fmt.Errorf("ruoyi: scan profile post: %w", err)
		}
		names = append(names, name)
	}
	if err := prows.Err(); err != nil {
		return nil, fmt.Errorf("ruoyi: profile post rows: %w", err)
	}
	return names, nil
}

// ProfileBody PUT /system/user/profile。
type ProfileBody struct {
	NickName    string `json:"nickName" validate:"required,min=1,max=30"`
	Phonenumber string `json:"phonenumber" validate:"omitempty,max=11"`
	Email       string `json:"email" validate:"omitempty,max=50"`
	Sex         string `json:"sex" validate:"omitempty,oneof=0|1|2"`
}

func (s *Store) editProfile(ctx context.Context, req *ProfileBody) (*R, error) {
	userID, err := strconv.ParseInt(userName(ctx), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: parse user id: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE sys_user SET nick_name = ?, phonenumber = ?, email = ?, sex = ?, update_by = ?, update_time = ?
		 WHERE user_id = ? AND del_flag = '0'`,
		req.NickName, req.Phonenumber, req.Email, req.Sex, userName(ctx), nowSeconds(), userID); err != nil {
		return nil, fmt.Errorf("ruoyi: update profile: %w", err)
	}
	return rc(), nil
}

// ProfilePwdReq PUT /system/user/profile/updatePwd?oldPassword=&newPassword=
type ProfilePwdReq struct {
	OldPassword string `json:"oldPassword" validate:"required,min=5,max=20"`
	NewPassword string `json:"newPassword" validate:"required,min=5,max=20"`
}

func (s *Store) updateProfilePwd(ctx context.Context, req *ProfilePwdReq) (*R, error) {
	userID, err := strconv.ParseInt(userName(ctx), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: parse user id: %w", err)
	}
	var hash string
	if err := s.db.QueryRowContext(ctx,
		`SELECT password FROM sys_user WHERE user_id = ? AND del_flag = '0'`, userID).Scan(&hash); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errUserNotFound
		}
		return nil, fmt.Errorf("ruoyi: load password: %w", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.OldPassword)); err != nil {
		return nil, errBadCredentials
	}
	newHash, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: hash password: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE sys_user SET password = ?, update_by = ?, update_time = ? WHERE user_id = ?`,
		string(newHash), userName(ctx), nowSeconds(), userID); err != nil {
		return nil, fmt.Errorf("ruoyi: change password: %w", err)
	}
	return rc(), nil
}

// ---- 角色：授权用户列表 / 批量授权 / 状态 / 数据权限 ----

// AuthUserR 角色授权用户列表行。
type AuthUserR struct {
	UserID      int64  `json:"userId"`
	UserName    string `json:"userName"`
	NickName    string `json:"nickName"`
	Email       string `json:"email"`
	Phonenumber string `json:"phonenumber"`
	Status      string `json:"status"`
	CreateTime  int64  `json:"createTime"`
}

// AuthUserListReq GET /system/role/authUser/{allocatedList,unallocatedList}。
type AuthUserListReq struct {
	PageReq
	RoleID      int64  `query:"roleId" validate:"required,min=1"`
	UserName    string `query:"userName"`
	Phonenumber string `query:"phonenumber"`
}

func (s *Store) queryAuthUsers(ctx context.Context, req *AuthUserListReq, allocated bool) (*TableR[AuthUserR], error) {
	args := []any{req.RoleID}
	where := " WHERE u.del_flag = '0'" +
		clause("u.user_name", req.UserName, &args) +
		clause("u.phonenumber", req.Phonenumber, &args)
	join := "JOIN sys_user_role ur ON u.user_id = ur.user_id AND ur.role_id = ?"
	if !allocated {
		join = "LEFT JOIN sys_user_role ur ON u.user_id = ur.user_id AND ur.role_id = ?"
		where += " AND ur.role_id IS NULL"
	}
	var total int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sys_user u `+join+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("ruoyi: count auth users: %w", err)
	}
	listArgs := append(args, req.PageSize, req.offset())
	rows, err := s.db.QueryContext(ctx,
		`SELECT u.user_id, u.user_name, u.nick_name, u.email, u.phonenumber, u.status, u.create_time
		 FROM sys_user u `+join+where+` ORDER BY u.user_id LIMIT ? OFFSET ?`, listArgs...)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list auth users: %w", err)
	}
	defer rows.Close()
	list := []AuthUserR{}
	for rows.Next() {
		var u AuthUserR
		if err := rows.Scan(
			&u.UserID, &u.UserName, &u.NickName, &u.Email,
			&u.Phonenumber, &u.Status, &u.CreateTime,
		); err != nil {
			return nil, fmt.Errorf("ruoyi: scan auth user: %w", err)
		}
		list = append(list, u)
	}
	return tableR(total, rowsOrEmpty(list)), rows.Err()
}

func (s *Store) allocatedUsers(ctx context.Context, req *AuthUserListReq) (*TableR[AuthUserR], error) {
	return s.queryAuthUsers(ctx, req, true)
}

func (s *Store) unallocatedUsers(ctx context.Context, req *AuthUserListReq) (*TableR[AuthUserR], error) {
	return s.queryAuthUsers(ctx, req, false)
}

// CancelAuthUserReq PUT /system/role/authUser/cancel，body {userId,roleId}。
type CancelAuthUserReq struct {
	UserID int64 `json:"userId" validate:"required,min=1"`
	RoleID int64 `json:"roleId" validate:"required,min=1"`
}

func (s *Store) cancelAuthUser(ctx context.Context, req *CancelAuthUserReq) (*R, error) {
	if req.UserID == 1 {
		return nil, errAdminProtected
	}
	if err := s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		exec := sqltx.Executor(txCtx, s.db)
		if !isSuperAdmin(txCtx) {
			if err := s.guardNonAdminManage(txCtx, exec, req.RoleID, []int64{req.UserID}); err != nil {
				return err
			}
		}
		if _, err := exec.ExecContext(txCtx,
			`DELETE FROM sys_user_role WHERE user_id = ? AND role_id = ?`, req.UserID, req.RoleID); err != nil {
			return fmt.Errorf("ruoyi: cancel auth user: %w", err)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return rc(), nil
}

func (s *Store) guardNonAdminManage(ctx context.Context, exec sqltx.DBTX, roleID int64, userIDs []int64) error {
	if adminRole, err := s.isRoleAdmin(ctx, exec, roleID); err != nil {
		return err
	} else if adminRole {
		return errAdminProtected
	}
	for _, uid := range userIDs {
		if adminUser, err := s.isTargetAdminUser(ctx, exec, uid); err != nil {
			return err
		} else if adminUser {
			return errAdminProtected
		}
	}
	return nil
}

// BatchAuthUserReq PUT /system/role/authUser/{cancelAll,selectAll}?roleId=&userIds=1,2
type BatchAuthUserReq struct {
	RoleID  int64  `query:"roleId" validate:"required,min=1"`
	UserIDs string `query:"userIds" validate:"required,min=1"`
}

func (s *Store) cancelAuthUserAll(ctx context.Context, req *BatchAuthUserReq) (*R, error) {
	ids, err := splitInt64s(req.UserIDs)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: parse userIds: %w", err)
	}
	if slices.Contains(ids, 1) {
		return nil, errAdminProtected
	}
	if err := s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		exec := sqltx.Executor(txCtx, s.db)
		if !isSuperAdmin(txCtx) {
			if err := s.guardNonAdminManage(txCtx, exec, req.RoleID, ids); err != nil {
				return err
			}
		}
		for _, id := range ids {
			if _, err := exec.ExecContext(txCtx,
				`DELETE FROM sys_user_role WHERE user_id = ? AND role_id = ?`, id, req.RoleID); err != nil {
				return fmt.Errorf("ruoyi: cancel auth user: %w", err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return rc(), nil
}

func (s *Store) selectAllAuthUser(ctx context.Context, req *BatchAuthUserReq) (*R, error) {
	ids, err := splitInt64s(req.UserIDs)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: parse userIds: %w", err)
	}
	if slices.Contains(ids, 1) {
		return nil, errAdminProtected
	}
	if err := s.checkAssignRolesAllowed(ctx, []int64{req.RoleID}); err != nil {
		return nil, err
	}
	if err := s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		exec := sqltx.Executor(txCtx, s.db)
		for _, id := range ids {
			if _, err := exec.ExecContext(txCtx,
				`INSERT OR IGNORE INTO sys_user_role (user_id, role_id) VALUES (?, ?)`, id, req.RoleID); err != nil {
				return fmt.Errorf("ruoyi: select auth user: %w", err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return rc(), nil
}

// RoleStatusReq PUT /system/role/changeStatus?roleId=&status=
type RoleStatusReq struct {
	RoleID int64  `query:"roleId" validate:"required,min=1"`
	Status string `query:"status" validate:"required,oneof=0|1"`
}

func (s *Store) changeRoleStatus(ctx context.Context, req *RoleStatusReq) (*R, error) {
	if req.RoleID == 1 {
		return nil, errAdminProtected
	}
	if err := s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		exec := sqltx.Executor(txCtx, s.db)
		if !isSuperAdmin(txCtx) {
			if err := s.guardNonAdminManage(txCtx, exec, req.RoleID, nil); err != nil {
				return err
			}
		}
		if _, err := exec.ExecContext(txCtx,
			`UPDATE sys_role SET status = ?, update_by = ?, update_time = ? WHERE role_id = ? AND del_flag = '0'`,
			req.Status, userName(txCtx), nowSeconds(), req.RoleID); err != nil {
			return fmt.Errorf("ruoyi: change role status: %w", err)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return rc(), nil
}

// RoleDataScopeReq PUT /system/role/dataScope，body {roleId,dataScope,deptIds}。
type RoleDataScopeReq struct {
	RoleID    int64   `json:"roleId" validate:"required,min=1"`
	DataScope string  `json:"dataScope" validate:"required,oneof=1|2|3|4|5"`
	DeptIDs   []int64 `json:"deptIds"`
}

func (s *Store) roleDataScope(ctx context.Context, req *RoleDataScopeReq) (*R, error) {
	if err := s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		exec := sqltx.Executor(txCtx, s.db)
		if !isSuperAdmin(txCtx) {
			if err := s.guardNonAdminManage(txCtx, exec, req.RoleID, nil); err != nil {
				return err
			}
		}
		if _, err := exec.ExecContext(txCtx,
			`UPDATE sys_role SET data_scope = ?, update_by = ?, update_time = ? WHERE role_id = ? AND del_flag = '0'`,
			req.DataScope, userName(txCtx), nowSeconds(), req.RoleID); err != nil {
			return fmt.Errorf("ruoyi: update data scope: %w", err)
		}
		if _, err := exec.ExecContext(txCtx, `DELETE FROM sys_role_dept WHERE role_id = ?`, req.RoleID); err != nil {
			return fmt.Errorf("ruoyi: clear role depts: %w", err)
		}
		if req.DataScope == "2" {
			for _, id := range req.DeptIDs {
				if _, err := exec.ExecContext(txCtx,
					`INSERT OR IGNORE INTO sys_role_dept (role_id, dept_id) VALUES (?, ?)`, req.RoleID, id); err != nil {
					return fmt.Errorf("ruoyi: insert role dept: %w", err)
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return rc(), nil
}

// ---- 拖拽排序（menu/dept 页）----

// MenuSortReq PUT /system/menu/updateSort，body {menuIds:"1,2",orderNums:"0,1"}。
type MenuSortReq struct {
	MenuIDs   string `json:"menuIds" validate:"required,min=1"`
	OrderNums string `json:"orderNums" validate:"required,min=1"`
}

func (s *Store) updateMenuSort(ctx context.Context, req *MenuSortReq) (*R, error) {
	const q = `UPDATE sys_menu SET order_num = ? WHERE menu_id = ?`
	if err := s.applySort(ctx, req.MenuIDs, req.OrderNums, q); err != nil {
		return nil, err
	}
	return rc(), nil
}

// DeptSortReq PUT /system/dept/updateSort，body {deptIds:"1,2",orderNums:"0,1"}。
type DeptSortReq struct {
	DeptIDs   string `json:"deptIds" validate:"required,min=1"`
	OrderNums string `json:"orderNums" validate:"required,min=1"`
}

func (s *Store) updateDeptSort(ctx context.Context, req *DeptSortReq) (*R, error) {
	const q = `UPDATE sys_dept SET order_num = ? WHERE dept_id = ?`
	if err := s.applySort(ctx, req.DeptIDs, req.OrderNums, q); err != nil {
		return nil, err
	}
	return rc(), nil
}

func (s *Store) applySort(ctx context.Context, ids, orders, stmt string) error {
	idList, err := splitInt64s(ids)
	if err != nil {
		return fmt.Errorf("ruoyi: parse sort ids: %w", err)
	}
	orderList, err := splitInt64s(orders)
	if err != nil {
		return fmt.Errorf("ruoyi: parse sort orders: %w", err)
	}
	if len(idList) != len(orderList) {
		return contract.NewError(contract.KindInvalidArgument, "", "ids 与 orderNums 长度不一致")
	}
	return s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		exec := sqltx.Executor(txCtx, s.db)
		for i, id := range idList {
			if _, err := exec.ExecContext(txCtx, stmt, orderList[i], id); err != nil {
				return fmt.Errorf("ruoyi: apply sort: %w", err)
			}
		}
		return nil
	})
}

// ---- 字典：类型下拉 / 字典数据 CRUD / 缓存刷新 ----

func (s *Store) dictTypeOptionSelect(ctx context.Context, _ *struct{}) (*DataR[[]DictTypeR], error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT dict_id, dict_name, dict_type, status, remark, create_time FROM sys_dict_type ORDER BY dict_id`)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: dict type optionselect: %w", err)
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
	return dataR(rowsOrEmpty(list)), rows.Err()
}

// DictDataPagedReq GET /system/dict/data/list（dict data 页表格）。
type DictDataPagedReq struct {
	PageReq
	DictType  string `query:"dictType"`
	DictLabel string `query:"dictLabel"`
	Status    string `query:"status"`
}

func (s *Store) listDictDataPaged(ctx context.Context, req *DictDataPagedReq) (*TableR[DictDataR], error) {
	args := []any{}
	where := " WHERE 1=1" +
		clauseEq("dict_type", req.DictType, &args) +
		clause("dict_label", req.DictLabel, &args) +
		clauseEq("status", req.Status, &args)
	var total int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sys_dict_data`+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("ruoyi: count dict data: %w", err)
	}
	listArgs := append(args, req.PageSize, req.offset())
	rows, err := s.db.QueryContext(ctx,
		`SELECT dict_code, dict_sort, dict_label, dict_value, dict_type, list_class, is_default, status, create_time
		 FROM sys_dict_data`+where+` ORDER BY dict_sort LIMIT ? OFFSET ?`, listArgs...)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list dict data paged: %w", err)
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
	return tableR(total, rowsOrEmpty(list)), rows.Err()
}

// DictDataCodeReq {dictCode} 路径参数。
type DictDataCodeReq struct {
	DictCode int64 `path:"dictCode" validate:"required,min=1"`
}

func (s *Store) getDictData(ctx context.Context, req *DictDataCodeReq) (*DataR[DictDataR], error) {
	var d DictDataR
	err := s.db.QueryRowContext(ctx,
		`SELECT dict_code, dict_sort, dict_label, dict_value, dict_type, list_class, is_default, status, create_time
		 FROM sys_dict_data WHERE dict_code = ?`, req.DictCode).
		Scan(
			&d.DictCode, &d.DictSort, &d.DictLabel, &d.DictValue, &d.DictType,
			&d.ListClass, &d.IsDefault, &d.Status, &d.CreateTime,
		)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errDictDataNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("ruoyi: get dict data: %w", err)
	}
	return dataR(d), nil
}

// DictDataBody POST/PUT /system/dict/data。
type DictDataBody struct {
	DictCode  int64  `json:"dictCode"`
	DictSort  int64  `json:"dictSort" validate:"required,min=0"`
	DictLabel string `json:"dictLabel" validate:"required,min=1,max=100"`
	DictValue string `json:"dictValue" validate:"required,min=1,max=100"`
	DictType  string `json:"dictType" validate:"required,min=1,max=100"`
	CSSClass  string `json:"cssClass" validate:"omitempty,max=100"`
	ListClass string `json:"listClass" validate:"omitempty,max=100"`
	IsDefault string `json:"isDefault" validate:"omitempty,oneof=Y|N"`
	Status    string `json:"status" validate:"omitempty,oneof=0|1"`
	Remark    string `json:"remark" validate:"omitempty,max=500"`
}

func (s *Store) addDictData(ctx context.Context, req *DictDataBody) (*R, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO sys_dict_data (
			dict_sort, dict_label, dict_value, dict_type, css_class,
			list_class, is_default, status, create_by, create_time, remark)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		req.DictSort, req.DictLabel, req.DictValue, req.DictType, req.CSSClass, req.ListClass,
		defaultStr(req.IsDefault, "N"), defaultStr(req.Status, "0"),
		userName(ctx), nowSeconds(), req.Remark)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: add dict data: %w", err)
	}
	if _, err := res.LastInsertId(); err != nil {
		return nil, fmt.Errorf("ruoyi: dict data id: %w", err)
	}
	return rc(), nil
}

func (s *Store) editDictData(ctx context.Context, req *DictDataBody) (*R, error) {
	if req.DictCode <= 0 {
		return nil, contract.NewError(contract.KindInvalidArgument, "", "dictCode 不能为空")
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE sys_dict_data SET dict_sort = ?, dict_label = ?, dict_value = ?, dict_type = ?,
			css_class = ?, list_class = ?, is_default = ?, status = ?,
			update_by = ?, update_time = ?, remark = ?
		 WHERE dict_code = ?`,
		req.DictSort, req.DictLabel, req.DictValue, req.DictType, req.CSSClass, req.ListClass,
		defaultStr(req.IsDefault, "N"), defaultStr(req.Status, "0"),
		userName(ctx), nowSeconds(), req.Remark, req.DictCode); err != nil {
		return nil, fmt.Errorf("ruoyi: edit dict data: %w", err)
	}
	return rc(), nil
}

// DictDataIDsReq DELETE /system/dict/data/{dictCode}（可逗号分隔批量）。
type DictDataIDsReq struct {
	IDs string `path:"dictCode" validate:"required,min=1"`
}

// PostIDsReq DELETE /system/post/{postId}（可逗号分隔批量）。
type PostIDsReq struct {
	IDs string `path:"postId" validate:"required,min=1"`
}

// NoticeIDsReq DELETE /system/notice/{noticeId}（可逗号分隔批量）。
type NoticeIDsReq struct {
	IDs string `path:"noticeId" validate:"required,min=1"`
}

// OperLogIDsReq DELETE /monitor/operlog/{operIds}（可逗号分隔批量）。
type OperLogIDsReq struct {
	IDs string `path:"operIds" validate:"required,min=1"`
}

func (s *Store) delDictData(ctx context.Context, req *DictDataIDsReq) (*R, error) {
	if err := s.deleteByIds(ctx, req.IDs, `DELETE FROM sys_dict_data WHERE dict_code = ?`); err != nil {
		return nil, err
	}
	return rc(), nil
}

func (s *Store) refreshDictCache(ctx context.Context, _ *struct{}) (*R, error)   { return rc(), nil }
func (s *Store) refreshConfigCache(ctx context.Context, _ *struct{}) (*R, error) { return rc(), nil }

// ---- 岗位 CRUD ----

// PostListReq GET /system/post/list。
type PostListReq struct {
	PageReq
	PostCode string `query:"postCode"`
	PostName string `query:"postName"`
	Status   string `query:"status"`
}

func (s *Store) listPosts(ctx context.Context, req *PostListReq) (*TableR[PostR], error) {
	args := []any{}
	where := " WHERE 1=1" +
		clause("post_code", req.PostCode, &args) +
		clause("post_name", req.PostName, &args) +
		clauseEq("status", req.Status, &args)
	var total int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sys_post`+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("ruoyi: count posts: %w", err)
	}
	listArgs := append(args, req.PageSize, req.offset())
	rows, err := s.db.QueryContext(ctx,
		`SELECT post_id, post_code, post_name, post_sort, status, remark, create_time
		 FROM sys_post`+where+` ORDER BY post_sort LIMIT ? OFFSET ?`, listArgs...)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list posts paged: %w", err)
	}
	defer rows.Close()
	list := []PostR{}
	for rows.Next() {
		var p PostR
		if err := rows.Scan(
			&p.PostID, &p.PostCode, &p.PostName, &p.PostSort,
			&p.Status, &p.Remark, &p.CreateTime,
		); err != nil {
			return nil, fmt.Errorf("ruoyi: scan post row: %w", err)
		}
		list = append(list, p)
	}
	return tableR(total, rowsOrEmpty(list)), rows.Err()
}

// PostIDReq {postId} 路径参数。
type PostIDReq struct {
	PostID int64 `path:"postId" validate:"required,min=1"`
}

func (s *Store) getPost(ctx context.Context, req *PostIDReq) (*DataR[PostR], error) {
	var p PostR
	err := s.db.QueryRowContext(ctx,
		`SELECT post_id, post_code, post_name, post_sort, status, remark, create_time
		 FROM sys_post WHERE post_id = ?`, req.PostID).
		Scan(&p.PostID, &p.PostCode, &p.PostName, &p.PostSort, &p.Status, &p.Remark, &p.CreateTime)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, contract.NewError(contract.KindNotFound, "", "岗位不存在")
	}
	if err != nil {
		return nil, fmt.Errorf("ruoyi: get post: %w", err)
	}
	return dataR(p), nil
}

// PostBody POST/PUT /system/post。
type PostBody struct {
	PostID   int64  `json:"postId"`
	PostCode string `json:"postCode" validate:"required,min=1,max=64"`
	PostName string `json:"postName" validate:"required,min=1,max=50"`
	PostSort int64  `json:"postSort" validate:"required,min=0"`
	Status   string `json:"status" validate:"omitempty,oneof=0|1"`
	Remark   string `json:"remark" validate:"omitempty,max=500"`
}

func (s *Store) addPost(ctx context.Context, req *PostBody) (*R, error) {
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO sys_post (post_code, post_name, post_sort, status, create_by, create_time, remark)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		req.PostCode, req.PostName, req.PostSort, defaultStr(req.Status, "0"),
		userName(ctx), nowSeconds(), req.Remark); err != nil {
		return nil, fmt.Errorf("ruoyi: add post: %w", err)
	}
	return rc(), nil
}

func (s *Store) editPost(ctx context.Context, req *PostBody) (*R, error) {
	if req.PostID <= 0 {
		return nil, contract.NewError(contract.KindInvalidArgument, "", "postId 不能为空")
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE sys_post SET post_code = ?, post_name = ?, post_sort = ?, status = ?,
			update_by = ?, update_time = ?, remark = ?
		 WHERE post_id = ?`,
		req.PostCode, req.PostName, req.PostSort, defaultStr(req.Status, "0"),
		userName(ctx), nowSeconds(), req.Remark, req.PostID); err != nil {
		return nil, fmt.Errorf("ruoyi: edit post: %w", err)
	}
	return rc(), nil
}

func (s *Store) delPost(ctx context.Context, req *PostIDsReq) (*R, error) {
	ids, err := splitInt64s(req.IDs)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: parse post ids: %w", err)
	}
	for _, id := range ids {
		var n int64
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sys_user_post WHERE post_id = ?`, id).Scan(&n); err != nil {
			return nil, fmt.Errorf("ruoyi: count post users: %w", err)
		}
		if n > 0 {
			return nil, errPostAssigned
		}
	}
	if err := s.deleteByIds(ctx, req.IDs, `DELETE FROM sys_post WHERE post_id = ?`); err != nil {
		return nil, err
	}
	return rc(), nil
}

// ---- 通知公告 CRUD ----

// NoticeListReq GET /system/notice/list。
type NoticeListReq struct {
	PageReq
	NoticeTitle string `query:"noticeTitle"`
	CreateBy    string `query:"createBy"`
	NoticeType  string `query:"noticeType"`
}

func (s *Store) listNotices(ctx context.Context, req *NoticeListReq) (*TableR[NoticeR], error) {
	args := []any{}
	where := " WHERE 1=1" +
		clause("notice_title", req.NoticeTitle, &args) +
		clause("create_by", req.CreateBy, &args) +
		clauseEq("notice_type", req.NoticeType, &args)
	var total int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sys_notice`+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("ruoyi: count notices: %w", err)
	}
	listArgs := append(args, req.PageSize, req.offset())
	rows, err := s.db.QueryContext(ctx,
		`SELECT notice_id, notice_title, notice_type, notice_content, status, create_by, create_time, remark
		 FROM sys_notice`+where+` ORDER BY notice_id DESC LIMIT ? OFFSET ?`, listArgs...)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: list notices: %w", err)
	}
	defer rows.Close()
	list := []NoticeR{}
	for rows.Next() {
		var created int64
		var n NoticeR
		if err := rows.Scan(
			&n.NoticeID, &n.NoticeTitle, &n.NoticeType, &n.NoticeContent,
			&n.Status, &n.CreateBy, &created, &n.Remark,
		); err != nil {
			return nil, fmt.Errorf("ruoyi: scan notice: %w", err)
		}
		n.CreateTime = noticeTime(created)
		list = append(list, n)
	}
	return tableR(total, rowsOrEmpty(list)), rows.Err()
}

// NoticeIDReq {noticeId} 路径参数。
type NoticeIDReq struct {
	NoticeID int64 `path:"noticeId" validate:"required,min=1"`
}

func (s *Store) getNotice(ctx context.Context, req *NoticeIDReq) (*DataR[NoticeR], error) {
	var created int64
	var n NoticeR
	err := s.db.QueryRowContext(ctx,
		`SELECT notice_id, notice_title, notice_type, notice_content, status, create_by, create_time, remark
		 FROM sys_notice WHERE notice_id = ?`, req.NoticeID).
		Scan(&n.NoticeID, &n.NoticeTitle, &n.NoticeType, &n.NoticeContent, &n.Status, &n.CreateBy, &created, &n.Remark)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNoticeNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("ruoyi: get notice: %w", err)
	}
	n.CreateTime = noticeTime(created)
	return dataR(n), nil
}

// NoticeBody POST/PUT /system/notice。
type NoticeBody struct {
	NoticeID      int64  `json:"noticeId"`
	NoticeTitle   string `json:"noticeTitle" validate:"required,min=1,max=50"`
	NoticeType    string `json:"noticeType" validate:"required,oneof=1|2"`
	NoticeContent string `json:"noticeContent" validate:"omitempty,max=2000"`
	Status        string `json:"status" validate:"omitempty,oneof=0|1"`
	Remark        string `json:"remark" validate:"omitempty,max=500"`
}

func (s *Store) addNotice(ctx context.Context, req *NoticeBody) (*R, error) {
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO sys_notice (notice_title, notice_type, notice_content, status, create_by, create_time, remark)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		req.NoticeTitle, req.NoticeType, req.NoticeContent, defaultStr(req.Status, "0"),
		userName(ctx), nowSeconds(), req.Remark); err != nil {
		return nil, fmt.Errorf("ruoyi: add notice: %w", err)
	}
	return rc(), nil
}

func (s *Store) editNotice(ctx context.Context, req *NoticeBody) (*R, error) {
	if req.NoticeID <= 0 {
		return nil, contract.NewError(contract.KindInvalidArgument, "", "noticeId 不能为空")
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE sys_notice SET notice_title = ?, notice_type = ?, notice_content = ?, status = ?,
			update_by = ?, update_time = ?, remark = ?
		 WHERE notice_id = ?`,
		req.NoticeTitle, req.NoticeType, req.NoticeContent, defaultStr(req.Status, "0"),
		userName(ctx), nowSeconds(), req.Remark, req.NoticeID); err != nil {
		return nil, fmt.Errorf("ruoyi: edit notice: %w", err)
	}
	return rc(), nil
}

func (s *Store) delNotice(ctx context.Context, req *NoticeIDsReq) (*R, error) {
	if err := s.deleteByIds(ctx, req.IDs, `DELETE FROM sys_notice WHERE notice_id = ?`); err != nil {
		return nil, err
	}
	return rc(), nil
}

// ---- 操作日志：批量删除（列表页勾选删除）----

func (s *Store) delOperLogs(ctx context.Context, req *OperLogIDsReq) (*R, error) {
	if err := s.deleteByIds(ctx, req.IDs, `DELETE FROM sys_oper_log WHERE oper_id = ?`); err != nil {
		return nil, err
	}
	return rc(), nil
}

// ---- 小工具 ----

// splitInt64s 解析逗号分隔的整数 id（前端删除接口传 "1,2,3"）。
func splitInt64s(s string) ([]int64, error) {
	parts := strings.Split(s, ",")
	ids := make([]int64, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		v, err := strconv.ParseInt(p, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("bad id %q: %w", p, err)
		}
		ids = append(ids, v)
	}
	if len(ids) == 0 {
		return nil, contract.NewError(contract.KindInvalidArgument, "", "id 列表为空")
	}
	return ids, nil
}

func (s *Store) deleteByIds(ctx context.Context, ids, stmt string) error {
	list, err := splitInt64s(ids)
	if err != nil {
		return fmt.Errorf("ruoyi: parse ids: %w", err)
	}
	return s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		exec := sqltx.Executor(txCtx, s.db)
		for _, id := range list {
			if _, err := exec.ExecContext(txCtx, stmt, id); err != nil {
				return fmt.Errorf("ruoyi: delete id %d: %w", id, err)
			}
		}
		return nil
	})
}

// defaultStr 空值取缺省（表列有 NOT NULL DEFAULT 语义）。
func defaultStr(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}
