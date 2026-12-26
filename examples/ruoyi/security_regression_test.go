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

	// 普通管理员可正常给普通用户授予非超管角色。
	ta.Put("/system/user/authRole?userId=2&roleIds=2").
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
