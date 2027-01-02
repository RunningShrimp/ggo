package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"path/filepath"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/testkit"
)

// newRuoYiAppWithOperLog 组装带 operLogMiddleware 与 DB 访问句柄的测试应用。
func newRuoYiAppWithOperLog(t *testing.T) (*testkit.TestApp, *sql.DB, *operLogQueue) {
	t.Helper()
	bundle, err := openDB(filepath.Join(t.TempDir(), "ruoyi-sec.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = bundle.OnStop(context.Background()) })
	queue, err := newOperLogQueue(bundle.SQL())
	if err != nil {
		t.Fatalf("operlog queue: %v", err)
	}
	loginLogQ, err := newLoginLogQueue(bundle.SQL())
	if err != nil {
		t.Fatalf("loginlog queue: %v", err)
	}
	store, err := NewStore(WithDB(bundle.SQL()), WithLogs(queue))
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	authSvc, err := NewAuthService(
		WithAuthDB(bundle.SQL()),
		WithSecret([]byte("ruoyi-test-secret-32-bytes-long!")),
		WithIssuer("ruoyi-ggo"),
		WithAudience("ruoyi-web"),
		WithTTL(30*time.Minute),
		WithLoginLog(loginLogQ),
	)
	if err != nil {
		t.Fatalf("auth: %v", err)
	}
	verifier, err := authSvc.newJWTVerifier()
	if err != nil {
		t.Fatalf("verifier: %v", err)
	}
	dbComp := dbHealthModule{name: "sqlite", hc: bundle, stop: bundle}
	hr, err := host.NewHealthRunner(host.WithHealthComponents(dbComp))
	if err != nil {
		t.Fatalf("health runner: %v", err)
	}
	startTestPool(t, queue.pool)
	startTestPool(t, loginLogQ.pool)
	ta := testkit.NewAppWithOptions(t,
		func(s *httpx.Server) {
			store.registerRoutes(s, authSvc)
			registerReadyz(s, hr)
		},
		httpx.WithAuthVerifier(verifier),
		httpx.WithErrorMapper(errorMapper),
		httpx.WithMiddleware(requestMetaMiddleware, operLogMiddleware(queue)),
		httpx.WithPostAuthMiddleware(operLogPrincipalMiddleware),
	)
	return ta, bundle.SQL(), queue
}

// TestAuthRoleRequiresPermissionAndProtectsAdmin 验证权限收口与超级管理员保护。
func TestAuthRoleRequiresPermissionAndProtectsAdmin(t *testing.T) {
	ta := newRuoYiApp(t)
	adminToken := login(t, ta, "admin", "admin123")
	ryToken := login(t, ta, "ry", "admin123")

	// 1. 低权限用户（ry / role 2）越权写操作全部 403。
	ta.Put("/system/user/authRole?userId=2&roleIds=1").
		Header("Authorization", "Bearer "+ryToken).Do().AssertStatus(403)
	ta.Put("/system/menu/updateSort").
		Header("Authorization", "Bearer "+ryToken).
		JSON(map[string]string{"menuIds": "100,101", "orderNums": "9,8"}).
		Do().AssertStatus(403)
	ta.Put("/system/dept/updateSort").
		Header("Authorization", "Bearer "+ryToken).
		JSON(map[string]string{"deptIds": "101,102", "orderNums": "3,4"}).
		Do().AssertStatus(403)
	ta.Post("/system/notice").
		Header("Authorization", "Bearer "+ryToken).
		JSON(map[string]string{"noticeTitle": "hack", "noticeType": "1", "noticeContent": "x"}).
		Do().AssertStatus(403)
	ta.Put("/system/notice").
		Header("Authorization", "Bearer "+ryToken).
		JSON(map[string]any{"noticeId": 1, "noticeTitle": "hack", "noticeType": "1", "noticeContent": "x"}).
		Do().AssertStatus(403)
	ta.Delete("/system/notice/1").
		Header("Authorization", "Bearer "+ryToken).Do().AssertStatus(403)

	// 2. 创建零权限用户，确认 authRole/deptTree/roleMenuTreeselect/notice 读接口也要求显式权限。
	ta.Post("/system/role").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
		"roleName": "无权角色", "roleKey": "noperm", "roleSort": 9, "status": "0", "menuIds": []int64{},
	}).Do().AssertStatus(200)
	ta.Post("/system/user").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
		"userName": "noperm", "nickName": "无权用户", "password": "Test@123456",
		"deptId": 100, "roleIds": []int64{3}, "status": "0",
	}).Do().AssertStatus(200)
	noPermToken := login(t, ta, "noperm", "Test@123456")
	for _, path := range []string{
		"/system/user/authRole/2",
		"/system/role/deptTree/2",
		"/system/menu/roleMenuTreeselect/2",
		"/system/notice/list?pageNum=1&pageSize=10",
		"/system/notice/1",
	} {
		ta.Get(path).Header("Authorization", "Bearer "+noPermToken).Do().AssertStatus(403)
	}

	// 3. 创建拥有 system:user:query/add/edit 但非 admin 的普通管理员角色（role 4 / user 4）。
	ta.Post("/system/role").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
		"roleName": "普通管理员", "roleKey": "subadmin", "roleSort": 10, "status": "0",
		"menuIds": []int64{100, 1001, 1002, 1003},
	}).Do().AssertStatus(200)
	ta.Post("/system/user").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
		"userName": "subadmin", "nickName": "普通管理员", "password": "Test@123456",
		"deptId": 100, "roleIds": []int64{4}, "status": "0",
	}).Do().AssertStatus(200)
	subAdminToken := login(t, ta, "subadmin", "Test@123456")

	// 普通管理员不可授予 role_id=1，也不可篡改 user_id=1。
	ta.Put("/system/user/authRole?userId=2&roleIds=1").
		Header("Authorization", "Bearer "+subAdminToken).Do().AssertStatus(403)
	ta.Put("/system/user/authRole?userId=1&roleIds=2").
		Header("Authorization", "Bearer "+subAdminToken).Do().AssertStatus(403)
	ta.Post("/system/user").Header("Authorization", "Bearer "+subAdminToken).JSON(map[string]any{
		"userName": "escuser", "nickName": "提权用户", "password": "Test@123456",
		"deptId": 100, "roleIds": []int64{1}, "status": "0",
	}).Do().AssertStatus(403)
	ta.Put("/system/user").Header("Authorization", "Bearer "+subAdminToken).JSON(map[string]any{
		"userId": 2, "nickName": "ry", "roleIds": []int64{1}, "status": "0",
	}).Do().AssertStatus(403)

	// 普通管理员不可授予包含自身未持有菜单的角色（如 role 2 含 101/1101 等）。
	ta.Put("/system/user/authRole?userId=2&roleIds=2").
		Header("Authorization", "Bearer "+subAdminToken).Do().AssertStatus(403)

	// 创建菜单子集角色（role 5，仅含 {100, 1001}），普通管理员可正常授予。
	ta.Post("/system/role").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
		"roleName": "用户只读", "roleKey": "userviewer", "roleSort": 11, "status": "0",
		"menuIds": []int64{100, 1001},
	}).Do().AssertStatus(200)
	ta.Put("/system/user/authRole?userId=2&roleIds=5").
		Header("Authorization", "Bearer "+subAdminToken).Do().AssertStatus(200)

	// 即使超管本人也不能通过 authRole 篡改 user_id=1。
	ta.Put("/system/user/authRole?userId=1&roleIds=2").
		Header("Authorization", "Bearer "+adminToken).Do().AssertStatus(403)
}

// TestOperLogRejectsForgedUnsignedJWT 验证伪造未验签 JWT 不得写入 oper_name="admin"。
func TestOperLogRejectsForgedUnsignedJWT(t *testing.T) {
	ta, db, _ := newRuoYiAppWithOperLog(t)
	adminToken := login(t, ta, "admin", "admin123")

	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"1","uname":"admin","roles":["admin"]}`))
	forged := header + "." + payload + ".forgedsig"

	// 匿名请求携带伪造未验签 JWT 调用受保护写接口与公开写接口。
	ta.Post("/system/post").
		Header("Authorization", "Bearer "+forged).
		JSON(map[string]any{"postCode": "x", "postName": "x", "postSort": 1}).
		Do().AssertStatus(401)
	ta.Post("/login").
		Header("Authorization", "Bearer "+forged).
		JSON(map[string]string{"username": "admin", "password": "wrong-pass"}).
		Do().AssertStatus(401)

	// 等待异步队列落库（轮询最多 2s，至少写入 2 条）。
	deadline := time.Now().Add(2 * time.Second)
	for {
		var total int
		if err := db.QueryRow(`SELECT COUNT(1) FROM sys_oper_log`).Scan(&total); err != nil {
			t.Fatalf("count operlog: %v", err)
		}
		if total >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("operlog queue did not flush forged requests: total=%d", total)
		}
		time.Sleep(20 * time.Millisecond)
	}

	var forgedAdminCount int
	if err := db.QueryRow(`SELECT COUNT(1) FROM sys_oper_log WHERE oper_name = 'admin'`).Scan(&forgedAdminCount); err != nil {
		t.Fatalf("query forged operlog: %v", err)
	}
	if forgedAdminCount != 0 {
		t.Fatalf("forged unsigned JWT recorded oper_name='admin' %d time(s)", forgedAdminCount)
	}

	// 对照：合法 admin JWT 的写请求必须正确记录 oper_name="admin"。
	ta.Post("/system/post").
		Header("Authorization", "Bearer "+adminToken).
		JSON(map[string]any{"postCode": "legit", "postName": "合法岗", "postSort": 5, "status": "0"}).
		Do().AssertStatus(200)

	deadline = time.Now().Add(2 * time.Second)
	for {
		var n int
		if err := db.QueryRow(`SELECT COUNT(1) FROM sys_oper_log WHERE oper_name = 'admin' AND oper_url = '/system/post'`).Scan(&n); err != nil {
			t.Fatalf("query legit operlog: %v", err)
		}
		if n >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected authenticated admin operlog row for POST /system/post")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestCommonRoleCannotRemoveOperLog verifies role 2 lacks menu 1151 (monitor:operlog:remove).
func TestCommonRoleCannotRemoveOperLog(t *testing.T) {
	ta := newRuoYiApp(t)
	ryToken := login(t, ta, "ry", "admin123")
	ta.Delete("/monitor/operlog/999").Header("Authorization", "Bearer "+ryToken).Do().AssertStatus(403)
	ta.Delete("/monitor/operlog/clean").Header("Authorization", "Bearer "+ryToken).Do().AssertStatus(403)
}

// TestRoleMenuEscalationAndAdminKeyGuard verifies non-superadmins cannot grant unheld menus
// or create/modify roles with roleKey == "admin".
func TestRoleMenuEscalationAndAdminKeyGuard(t *testing.T) {
	ta := newRuoYiApp(t)
	adminToken := login(t, ta, "admin", "admin123")

	// Create a sub-admin role (role 3) holding only role management menus (101, 1101, 1102, 1103).
	ta.Post("/system/role").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
		"roleName": "角色管理员", "roleKey": "roleadmin", "roleSort": 5, "status": "0",
		"menuIds": []int64{101, 1101, 1102, 1103},
	}).Do().AssertStatus(200)
	ta.Post("/system/user").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
		"userName": "roleadmin", "nickName": "角色管理员", "password": "Test@123456",
		"deptId": 100, "roleIds": []int64{3}, "status": "0",
	}).Do().AssertStatus(200)
	subToken := login(t, ta, "roleadmin", "Test@123456")

	// 1. Sub-admin cannot add a role with roleKey == "admin".
	ta.Post("/system/role").Header("Authorization", "Bearer "+subToken).JSON(map[string]any{
		"roleName": "伪超管", "roleKey": "admin", "roleSort": 9, "status": "0",
		"menuIds": []int64{101},
	}).Do().AssertStatus(403)

	// 2. Sub-admin cannot edit role 2 to have roleKey == "admin".
	ta.Put("/system/role").Header("Authorization", "Bearer "+subToken).JSON(map[string]any{
		"roleId": 2, "roleName": "普通角色", "roleKey": "admin", "roleSort": 2, "status": "0",
		"menuIds": []int64{101},
	}).Do().AssertStatus(403)

	// 3. Sub-admin cannot edit role 2 to grant unheld menu 1004 (system:user:remove).
	ta.Put("/system/role").Header("Authorization", "Bearer "+subToken).JSON(map[string]any{
		"roleId": 2, "roleName": "普通角色", "roleKey": "common", "roleSort": 2, "status": "0",
		"menuIds": []int64{101, 1004},
	}).Do().AssertStatus(403)

	// 4. Sub-admin cannot add a new role with unheld menu 1004.
	ta.Post("/system/role").Header("Authorization", "Bearer "+subToken).JSON(map[string]any{
		"roleName": "提权角色", "roleKey": "escrole", "roleSort": 8, "status": "0",
		"menuIds": []int64{1004},
	}).Do().AssertStatus(403)

	// 5. Sub-admin CAN edit role 2 using a subset of its own held menus.
	ta.Put("/system/role").Header("Authorization", "Bearer "+subToken).JSON(map[string]any{
		"roleId": 2, "roleName": "普通角色", "roleKey": "common", "roleSort": 2, "status": "0",
		"menuIds": []int64{101, 1101},
	}).Do().AssertStatus(200)

	// 6. Disabled or soft-deleted roles held by sub-admin MUST NOT contribute grantable menus.
	ta.Post("/system/role").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
		"roleName": "停用角色", "roleKey": "disabledrole", "roleSort": 6, "status": "1",
		"menuIds": []int64{1004},
	}).Do().AssertStatus(200)
	ta.Post("/system/role").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
		"roleName": "已删角色", "roleKey": "deletedrole", "roleSort": 7, "status": "0",
		"menuIds": []int64{1114},
	}).Do().AssertStatus(200)
	ta.Delete("/system/role/5").Header("Authorization", "Bearer "+adminToken).Do().AssertStatus(200)
	ta.Put("/system/user/authRole?userId=3&roleIds=3,4,5").Header("Authorization", "Bearer "+adminToken).Do().AssertStatus(200)

	// Menu 1004 comes from disabled role 4; menu 1114 comes from soft-deleted role 5.
	ta.Post("/system/role").Header("Authorization", "Bearer "+subToken).JSON(map[string]any{
		"roleName": "借停用提权", "roleKey": "escdisabled", "roleSort": 11, "status": "0",
		"menuIds": []int64{1004},
	}).Do().AssertStatus(403)
	ta.Put("/system/role").Header("Authorization", "Bearer "+subToken).JSON(map[string]any{
		"roleId": 2, "roleName": "普通角色", "roleKey": "common", "roleSort": 2, "status": "0",
		"menuIds": []int64{101, 1114},
	}).Do().AssertStatus(403)
}

// TestLoadPermsIgnoresInactiveAndDeletedRoles verifies that disabling (status='1')
// or soft-deleting (del_flag='2') a role — including an admin role — revokes its
// permissions and admin expansion from loadPerms and /getInfo.
func TestLoadPermsIgnoresInactiveAndDeletedRoles(t *testing.T) {
	ta, db, _ := newRuoYiAppWithOperLog(t)
	adminToken := login(t, ta, "admin", "admin123")

	authSvc, err := NewAuthService(
		WithAuthDB(db),
		WithSecret([]byte("ruoyi-test-secret-32-bytes-long!")),
	)
	if err != nil {
		t.Fatalf("new auth service: %v", err)
	}

	// Create a non-admin role (role 3) with menu 1004 (system:user:remove) and user 3.
	ta.Post("/system/role").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
		"roleName": "删除员", "roleKey": "remover", "roleSort": 5, "status": "0",
		"menuIds": []int64{1004},
	}).Do().AssertStatus(200)
	ta.Post("/system/user").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
		"userName": "remover", "nickName": "删除员", "password": "Test@123456",
		"deptId": 100, "roleIds": []int64{3}, "status": "0",
	}).Do().AssertStatus(200)
	remToken := login(t, ta, "remover", "Test@123456")

	// Baseline: active non-admin role grants system:user:remove.
	var info GetInfoResp
	ta.Get("/getInfo").Header("Authorization", "Bearer "+remToken).Do().AssertStatus(200).Decode(&info)
	if !containsString(info.Perms, "system:user:remove") {
		t.Fatalf("expected active role to grant system:user:remove, got %v", info.Perms)
	}

	// Disable non-admin role (status='1') -> revoked in loadPerms and /getInfo.
	if _, err := db.Exec(`UPDATE sys_role SET status = '1' WHERE role_id = 3`); err != nil {
		t.Fatalf("disable role 3: %v", err)
	}
	perms, err := authSvc.loadPerms(context.Background(), 3)
	if err != nil {
		t.Fatalf("loadPerms disabled role: %v", err)
	}
	if len(perms) != 0 {
		t.Fatalf("expected disabled non-admin role perms empty, got %v", perms)
	}
	info = GetInfoResp{}
	ta.Get("/getInfo").Header("Authorization", "Bearer "+remToken).Do().AssertStatus(200).Decode(&info)
	if len(info.Perms) != 0 {
		t.Fatalf("expected /getInfo perms empty for disabled role, got %v", info.Perms)
	}

	// Re-enable then soft-delete non-admin role (del_flag='2') -> revoked in loadPerms and /getInfo.
	if _, err := db.Exec(`UPDATE sys_role SET status = '0', del_flag = '2' WHERE role_id = 3`); err != nil {
		t.Fatalf("soft-delete role 3: %v", err)
	}
	perms, err = authSvc.loadPerms(context.Background(), 3)
	if err != nil {
		t.Fatalf("loadPerms soft-deleted role: %v", err)
	}
	if len(perms) != 0 {
		t.Fatalf("expected soft-deleted non-admin role perms empty, got %v", perms)
	}
	info = GetInfoResp{}
	ta.Get("/getInfo").Header("Authorization", "Bearer "+remToken).Do().AssertStatus(200).Decode(&info)
	if len(info.Perms) != 0 {
		t.Fatalf("expected /getInfo perms empty for soft-deleted role, got %v", info.Perms)
	}

	// Disable admin role (role_id=1, status='1') -> no admin expansion in loadPerms or /getInfo.
	if _, err := db.Exec(`UPDATE sys_role SET status = '1' WHERE role_id = 1`); err != nil {
		t.Fatalf("disable admin role: %v", err)
	}
	perms, err = authSvc.loadPerms(context.Background(), 1)
	if err != nil {
		t.Fatalf("loadPerms disabled admin role: %v", err)
	}
	if len(perms) != 0 {
		t.Fatalf("expected disabled admin role perms empty, got %v", perms)
	}
	info = GetInfoResp{}
	ta.Get("/getInfo").Header("Authorization", "Bearer "+adminToken).Do().AssertStatus(200).Decode(&info)
	if len(info.Perms) != 0 || len(info.RoleKeys) != 0 {
		t.Fatalf("expected /getInfo empty for disabled admin role, got roles=%v perms=%v", info.RoleKeys, info.Perms)
	}

	// Re-enable then soft-delete admin role (role_id=1, del_flag='2') -> no admin expansion.
	if _, err := db.Exec(`UPDATE sys_role SET status = '0', del_flag = '2' WHERE role_id = 1`); err != nil {
		t.Fatalf("soft-delete admin role: %v", err)
	}
	perms, err = authSvc.loadPerms(context.Background(), 1)
	if err != nil {
		t.Fatalf("loadPerms soft-deleted admin role: %v", err)
	}
	if len(perms) != 0 {
		t.Fatalf("expected soft-deleted admin role perms empty, got %v", perms)
	}
	info = GetInfoResp{}
	ta.Get("/getInfo").Header("Authorization", "Bearer "+adminToken).Do().AssertStatus(200).Decode(&info)
	if len(info.Perms) != 0 || len(info.RoleKeys) != 0 {
		t.Fatalf("expected /getInfo empty for soft-deleted admin role, got roles=%v perms=%v", info.RoleKeys, info.Perms)
	}
}

func containsString(ss []string, target string) bool {
	for _, s := range ss {
		if s == target {
			return true
		}
	}
	return false
}

// TestRoleAndMenuPrivilegeEscalationBlocked verifies non-superadmins cannot escalate via
// user/role assignment (non-id-1 admin roleKey or unheld menus) or menu perms creation/edit.
func TestRoleAndMenuPrivilegeEscalationBlocked(t *testing.T) {
	ta, db, _ := newRuoYiAppWithOperLog(t)
	adminToken := login(t, ta, "admin", "admin123")

	// Create a sub-admin role (role 3) with user, role, and menu edit permissions only.
	ta.Post("/system/role").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
		"roleName": "委派管理员", "roleKey": "delegated", "roleSort": 5, "status": "0",
		"menuIds": []int64{100, 1001, 1002, 1003, 101, 1101, 1102, 1103, 102, 1111, 1112, 1113},
	}).Do().AssertStatus(200)
	ta.Post("/system/user").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
		"userName": "delegated", "nickName": "委派管理员", "password": "Test@123456",
		"deptId": 100, "roleIds": []int64{3}, "status": "0",
	}).Do().AssertStatus(200)
	subToken := login(t, ta, "delegated", "Test@123456")

	// Create a role (role 4) granting unheld menu 1004 (system:user:remove).
	ta.Post("/system/role").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
		"roleName": "高权角色", "roleKey": "highpriv", "roleSort": 6, "status": "0",
		"menuIds": []int64{1004},
	}).Do().AssertStatus(200)

	// All four assignment endpoints must reject unheld-menu role 4 for sub-admin.
	ta.Post("/system/user").Header("Authorization", "Bearer "+subToken).JSON(map[string]any{
		"userName": "esc1", "nickName": "esc1", "password": "Test@123456",
		"deptId": 100, "roleIds": []int64{4}, "status": "0",
	}).Do().AssertStatus(403)
	ta.Put("/system/user").Header("Authorization", "Bearer "+subToken).JSON(map[string]any{
		"userId": 2, "nickName": "ry", "roleIds": []int64{4}, "status": "0",
	}).Do().AssertStatus(403)
	ta.Put("/system/user/authRole?userId=2&roleIds=4").
		Header("Authorization", "Bearer "+subToken).Do().AssertStatus(403)
	ta.Put("/system/role/authUser/selectAll?roleId=4&userIds=2").
		Header("Authorization", "Bearer "+subToken).Do().AssertStatus(403)

	// Verify addUser/editUser/insertUserAuthRole/selectAllAuthUser reject a non-id-1 role with role_key='admin'.
	if _, err := db.Exec(`UPDATE sys_role SET role_key = 'admin-temp' WHERE role_id = 1`); err != nil {
		t.Fatalf("temp rename role 1: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO sys_role (role_id, role_name, role_key, role_sort, data_scope, status, del_flag)
		VALUES (9, '影子超管', 'admin', 9, '1', '0', '0')`); err != nil {
		t.Fatalf("insert shadow admin role: %v", err)
	}
	ta.Post("/system/user").Header("Authorization", "Bearer "+subToken).JSON(map[string]any{
		"userName": "esc2", "nickName": "esc2", "password": "Test@123456",
		"deptId": 100, "roleIds": []int64{9}, "status": "0",
	}).Do().AssertStatus(403)
	ta.Put("/system/user").Header("Authorization", "Bearer "+subToken).JSON(map[string]any{
		"userId": 2, "nickName": "ry", "roleIds": []int64{9}, "status": "0",
	}).Do().AssertStatus(403)
	ta.Put("/system/user/authRole?userId=2&roleIds=9").
		Header("Authorization", "Bearer "+subToken).Do().AssertStatus(403)
	ta.Put("/system/role/authUser/selectAll?roleId=9&userIds=2").
		Header("Authorization", "Bearer "+subToken).Do().AssertStatus(403)
	if _, err := db.Exec(`DELETE FROM sys_role WHERE role_id = 9`); err != nil {
		t.Fatalf("delete shadow role: %v", err)
	}
	if _, err := db.Exec(`UPDATE sys_role SET role_key = 'admin' WHERE role_id = 1`); err != nil {
		t.Fatalf("restore role 1: %v", err)
	}

	// Verify addMenu/editMenu reject unheld perms (system:user:remove) for non-superadmin,
	// while permitting a perm the caller already holds (system:user:list).
	ta.Post("/system/menu").Header("Authorization", "Bearer "+subToken).JSON(map[string]any{
		"menuName": "提权按钮", "parentId": 100, "orderNum": 9, "menuType": "F",
		"perms": "system:user:remove", "status": "0",
	}).Do().AssertStatus(403)
	ta.Put("/system/menu").Header("Authorization", "Bearer "+subToken).JSON(map[string]any{
		"menuId": 1001, "menuName": "用户查询", "parentId": 100, "orderNum": 1, "menuType": "F",
		"perms": "system:user:remove", "status": "0",
	}).Do().AssertStatus(403)
	ta.Post("/system/menu").Header("Authorization", "Bearer "+subToken).JSON(map[string]any{
		"menuName": "合规按钮", "parentId": 100, "orderNum": 10, "menuType": "F",
		"perms": "system:user:list", "status": "0",
	}).Do().AssertStatus(200)
}

type failingHealthComp struct {
	name string
	err  error
}

func (f failingHealthComp) Name() string                 { return f.name }
func (f failingHealthComp) Health(context.Context) error { return f.err }

// TestRuoYiRemediationGuards verifies target-admin protection, non-id-1 admin role guards,
// menu perms wipe/delete protection, tree non-promotion, dept constraints, positive-ID/404 edits,
// and sanitized public /readyz responses.
func TestRuoYiRemediationGuards(t *testing.T) {
	ta, db, _ := newRuoYiAppWithOperLog(t)
	adminToken := login(t, ta, "admin", "admin123")

	// Create a non-superadmin manager (user 3) with user/role/menu management permissions.
	ta.Post("/system/role").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
		"roleName": "委派管", "roleKey": "mgrsub", "roleSort": 5, "status": "0",
		"menuIds": []int64{100, 1001, 1002, 1003, 1004, 1007, 101, 1101, 1102, 1103, 1104, 102, 1111, 1112, 1113, 1114},
	}).Do().AssertStatus(200)
	ta.Post("/system/user").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
		"userName": "mgrsub", "nickName": "委派管", "password": "Test@123456",
		"deptId": 100, "roleIds": []int64{3}, "status": "0",
	}).Do().AssertStatus(200)
	subToken := login(t, ta, "mgrsub", "Test@123456")

	// Create a second admin user (user 4) holding role_id=1.
	ta.Post("/system/user").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
		"userName": "admin2", "nickName": "副超管", "password": "Test@123456",
		"deptId": 100, "roleIds": []int64{1}, "status": "0",
	}).Do().AssertStatus(200)

	// Non-superadmin cannot resetPwd, changeStatus, editUser, delUser, or insertUserAuthRole on user 4.
	ta.Put("/system/user/resetPwd").Header("Authorization", "Bearer "+subToken).
		JSON(map[string]any{"userId": 4, "password": "hacked123"}).Do().AssertStatus(403)
	ta.Put("/system/user/changeStatus").Header("Authorization", "Bearer "+subToken).
		JSON(map[string]any{"userId": 4, "status": "1"}).Do().AssertStatus(403)
	ta.Put("/system/user").Header("Authorization", "Bearer "+subToken).
		JSON(map[string]any{"userId": 4, "nickName": "pwned", "roleIds": []int64{3}, "status": "0"}).Do().AssertStatus(403)
	ta.Delete("/system/user/4").Header("Authorization", "Bearer "+subToken).Do().AssertStatus(403)
	ta.Put("/system/user/authRole?userId=4&roleIds=3").Header("Authorization", "Bearer "+subToken).Do().AssertStatus(403)

	// Non-superadmin cannot edit or delete a non-id-1 role whose existing role_key is 'admin'.
	if _, err := db.Exec(`UPDATE sys_role SET role_key = 'admin-orig' WHERE role_id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO sys_role (role_id, role_name, role_key, role_sort, data_scope, status, del_flag)
		VALUES (9, '影子管理员', 'admin', 9, '1', '0', '0')`); err != nil {
		t.Fatal(err)
	}
	ta.Put("/system/role").Header("Authorization", "Bearer "+subToken).JSON(map[string]any{
		"roleId": 9, "roleName": "降权", "roleKey": "notadmin", "roleSort": 9, "status": "0", "menuIds": []int64{},
	}).Do().AssertStatus(403)
	ta.Delete("/system/role/9").Header("Authorization", "Bearer "+subToken).Do().AssertStatus(403)
	if _, err := db.Exec(`DELETE FROM sys_role WHERE role_id = 9`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE sys_role SET role_key = 'admin' WHERE role_id = 1`); err != nil {
		t.Fatal(err)
	}

	// Non-superadmin cannot wipe perms="" on restricted menu 1044 (system:post:remove) or delete system/restricted menus.
	ta.Put("/system/menu").Header("Authorization", "Bearer "+subToken).JSON(map[string]any{
		"menuId": 1044, "menuName": "岗位删除", "parentId": 104, "orderNum": 4, "menuType": "F", "perms": "", "status": "0",
	}).Do().AssertStatus(403)
	ta.Delete("/system/menu/1044").Header("Authorization", "Bearer "+subToken).Do().AssertStatus(403)
	ta.Delete("/system/menu/1").Header("Authorization", "Bearer "+subToken).Do().AssertStatus(403)

	// Dept and menu trees must NOT promote children of disabled parents to roots.
	if _, err := db.Exec(`UPDATE sys_dept SET status = '1' WHERE dept_id = 101`); err != nil {
		t.Fatal(err)
	}
	var deptTree []*TreeNode
	ta.Get("/system/dept/treeselect").Header("Authorization", "Bearer "+adminToken).
		Do().AssertStatus(200).DecodeEnvelope("data", &deptTree)
	for _, root := range deptTree {
		if root.ID == 103 || root.ID == 104 {
			t.Fatalf("child dept %d promoted to root when parent 101 is disabled: %+v", root.ID, deptTree)
		}
	}
	// addDept rejects disabled parent 101 and deleted parent.
	ta.Post("/system/dept").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
		"parentId": 101, "deptName": "禁用下级", "orderNum": 1, "status": "0",
	}).Do().AssertStatus(409)
	if _, err := db.Exec(`UPDATE sys_dept SET del_flag = '2' WHERE dept_id = 102`); err != nil {
		t.Fatal(err)
	}
	ta.Post("/system/dept").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
		"parentId": 102, "deptName": "已删下级", "orderNum": 1, "status": "0",
	}).Do().AssertStatus(404)
	// delDept rejects deleting dept 103 which has active user admin.
	ta.Delete("/system/dept/103").Header("Authorization", "Bearer "+adminToken).Do().AssertStatus(409)

	// Menu tree does NOT promote child menu 1001 when parent 100 is disabled.
	if _, err := db.Exec(`UPDATE sys_menu SET status = '1' WHERE menu_id = 100`); err != nil {
		t.Fatal(err)
	}
	var roleMenu MenuTreeResp
	ta.Get("/system/menu/roleMenuTreeselect/1").Header("Authorization", "Bearer "+adminToken).
		Do().AssertStatus(200).Decode(&roleMenu)
	for _, root := range roleMenu.Menus {
		if root.ID == 1001 {
			t.Fatalf("child menu 1001 promoted to root when parent 100 is disabled")
		}
	}

	// editUser, editRole, editMenu, editConfig require positive ID (400) and return 404 when missing.
	ta.Put("/system/user").Header("Authorization", "Bearer "+adminToken).
		JSON(map[string]any{"userId": 0, "nickName": "x"}).Do().AssertStatus(400)
	ta.Put("/system/user").Header("Authorization", "Bearer "+adminToken).
		JSON(map[string]any{"userId": 99999, "nickName": "x"}).Do().AssertStatus(404)
	ta.Put("/system/role").Header("Authorization", "Bearer "+adminToken).
		JSON(map[string]any{"roleId": 0, "roleName": "x", "roleKey": "x", "roleSort": 1}).Do().AssertStatus(400)
	ta.Put("/system/role").Header("Authorization", "Bearer "+adminToken).
		JSON(map[string]any{"roleId": 99999, "roleName": "x", "roleKey": "x", "roleSort": 1}).Do().AssertStatus(404)
	ta.Put("/system/menu").Header("Authorization", "Bearer "+adminToken).
		JSON(map[string]any{"menuId": 0, "menuName": "x", "menuType": "F"}).Do().AssertStatus(400)
	ta.Put("/system/menu").Header("Authorization", "Bearer "+adminToken).
		JSON(map[string]any{"menuId": 99999, "menuName": "x", "menuType": "F"}).Do().AssertStatus(404)
	ta.Put("/system/config").Header("Authorization", "Bearer "+adminToken).
		JSON(map[string]any{"configId": 0, "configName": "x", "configKey": "x", "configValue": "v"}).Do().AssertStatus(400)
	ta.Put("/system/config").Header("Authorization", "Bearer "+adminToken).
		JSON(map[string]any{"configId": 99999, "configName": "x", "configKey": "x", "configValue": "v"}).Do().AssertStatus(404)

	// /readyz returns minimal status/ready JSON without leaking internal component error maps.
	okBody := string(ta.Get("/readyz").Do().AssertStatus(200).Body())
	if okBody != "{\"status\":\"ok\",\"ready\":true}\n" {
		t.Fatalf("unexpected /readyz ok body: %q", okBody)
	}
	badHR, err := host.NewHealthRunner(host.WithHealthComponents(failingHealthComp{name: "secret-db", err: sql.ErrConnDone}))
	if err != nil {
		t.Fatal(err)
	}
	badApp := testkit.NewApp(t, func(s *httpx.Server) { registerReadyz(s, badHR) })
	badBody := string(badApp.Get("/readyz").Do().AssertStatus(503).Body())
	if badBody != "{\"status\":\"degraded\",\"ready\":false}\n" {
		t.Fatalf("unexpected /readyz degraded body: %q", badBody)
	}

	// Non-superadmin cannot cancelAuthUser/cancelAuthUserAll/changeRoleStatus/roleDataScope on admin role or admin user.
	if _, err := db.Exec(`INSERT OR IGNORE INTO sys_user_role (user_id, role_id) VALUES (4, 3)`); err != nil {
		t.Fatal(err)
	}
	ta.Put("/system/role/authUser/cancel").Header("Authorization", "Bearer "+subToken).
		JSON(map[string]any{"userId": 4, "roleId": 3}).Do().AssertStatus(403)
	ta.Put("/system/role/authUser/cancelAll?roleId=3&userIds=2,4").
		Header("Authorization", "Bearer "+subToken).Do().AssertStatus(403)
	// Shadow non-id-1 admin role (role_id=9, role_key='admin').
	if _, err := db.Exec(`UPDATE sys_role SET role_key = 'admin-orig' WHERE role_id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO sys_role (role_id, role_name, role_key, role_sort, data_scope, status, del_flag)
		VALUES (9, '影子超管2', 'admin', 9, '1', '0', '0')`); err != nil {
		t.Fatal(err)
	}
	ta.Put("/system/role/authUser/cancel").Header("Authorization", "Bearer "+subToken).
		JSON(map[string]any{"userId": 2, "roleId": 9}).Do().AssertStatus(403)
	ta.Put("/system/role/authUser/cancelAll?roleId=9&userIds=2").
		Header("Authorization", "Bearer "+subToken).Do().AssertStatus(403)
	ta.Put("/system/role/changeStatus?roleId=9&status=1").
		Header("Authorization", "Bearer "+subToken).Do().AssertStatus(403)
	ta.Put("/system/role/dataScope").Header("Authorization", "Bearer "+subToken).
		JSON(map[string]any{"roleId": 9, "dataScope": "2", "deptIds": []int64{100}}).Do().AssertStatus(403)
	if _, err := db.Exec(`DELETE FROM sys_role WHERE role_id = 9`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE sys_role SET role_key = 'admin' WHERE role_id = 1`); err != nil {
		t.Fatal(err)
	}
	// checkAssignRolesAllowed rejects soft-deleted role (del_flag='2') with 404.
	if _, err := db.Exec(`INSERT INTO sys_role (role_id, role_name, role_key, role_sort, data_scope, status, del_flag)
		VALUES (10, '已删角色', 'gone', 10, '1', '0', '2')`); err != nil {
		t.Fatal(err)
	}
	ta.Put("/system/user/authRole?userId=2&roleIds=10").
		Header("Authorization", "Bearer "+subToken).Do().AssertStatus(404)
}
