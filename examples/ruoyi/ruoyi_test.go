package main

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/kit/jobs"
	"github.com/RunningShrimp/ggo/testkit"
)

func startTestPool(t *testing.T, p *jobs.Pool) {
	t.Helper()
	if _, err := p.Bind(context.Background()); err != nil {
		t.Fatalf("bind pool %s: %v", p.Name(), err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = p.Serve(context.Background())
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = p.Drain(ctx)
		<-done
	})
}

// newRuoYiApp 组装一个内存外的临时 SQLite 全链路 TestApp（登录→JWT→鉴权→CRUD→健康）。
func newRuoYiApp(t *testing.T) *testkit.TestApp {
	t.Helper()
	bundle, err := openDB(filepath.Join(t.TempDir(), "ruoyi.db"))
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
	return testkit.NewAppWithOptions(t,
		func(s *httpx.Server) {
			store.registerRoutes(s, authSvc)
			registerReadyz(s, hr)
		},
		httpx.WithAuthVerifier(verifier),
		httpx.WithErrorMapper(errorMapper),
		httpx.WithMiddleware(requestMetaMiddleware),
	)
}

// login 走真实 /login 端点换一枚 HS256 JWT。
func login(t *testing.T, ta *testkit.TestApp, user, pass string) string {
	t.Helper()
	var resp LoginResp
	ta.Post("/login").JSON(map[string]string{"username": user, "password": pass}).
		Do().AssertStatus(200).Decode(&resp)
	if resp.Code != 200 || resp.Token == "" {
		t.Fatalf("login %s: code=%d token empty", user, resp.Code)
	}
	return resp.Token
}

func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

// TestLoginAndGetInfo 登录签发 → JWT 校验 → getInfo 回显权限。
func TestLoginAndGetInfo(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")

	var info struct {
		Code int `json:"code"`
		User struct {
			UserName string `json:"userName"`
		} `json:"user"`
		Roles []string `json:"roles"`
		Perms []string `json:"permissions"`
	}
	ta.Get("/getInfo").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&info)
	if info.Code != 200 || info.User.UserName != "admin" {
		t.Fatalf("getInfo: %+v", info)
	}
	if len(info.Perms) == 0 {
		t.Fatalf("admin perms empty: %+v", info.User)
	}

	// 无 token → 401（gGo 结构化错误直出）
	ta.Get("/system/user/list").Do().AssertStatus(401)
}

// TestBadLoginRejected 密码错误 → 401 + 若依 code!=200 语义经 ErrorMapper 映射。
func TestBadLoginRejected(t *testing.T) {
	ta := newRuoYiApp(t)
	ta.Post("/login").JSON(map[string]string{"username": "admin", "password": "wrong-pass"}).
		Do().AssertStatus(401)
}

// TestUserCRUD 管理员增删查 + admin 账号保护。
func TestUserCRUD(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")
	h := bearer(token)

	// 新增
	ta.Post("/system/user").Header("Authorization", "Bearer "+token).JSON(map[string]any{
		"userName": "testuser", "nickName": "测试用户", "password": "Test@123456",
		"deptId": 100, "roleIds": []int64{2}, "status": "0",
	}).Do().AssertStatus(200)

	// 列表按用户名过滤
	var list TableR[SysUser]
	ta.Get("/system/user/list?pageNum=1&pageSize=10&userName=testuser").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).AssertJSONPath("rows.0.userName", "testuser").Decode(&list)

	// admin 账号删除保护
	var del R
	ta.Delete("/system/user/1").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(403).Decode(&del)
	if del.Code == 200 {
		t.Fatalf("admin delete must be protected: %+v", del)
	}

	// 正常删除（删除新建的 testuser，其 ID=3）→ 再查为空
	ta.Delete("/system/user/3").Header("Authorization", "Bearer "+token).Do().AssertStatus(200)
	_ = h
	var after TableR[SysUser]
	ta.Get("/system/user/list?pageNum=1&pageSize=10&userName=testuser").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&after)
	if after.Total != 0 {
		t.Fatalf("deleted user still listed: %+v", after)
	}
}

// TestDeptTree 部门列表返回扁平结构（官方前端自行组树）。
func TestDeptTree(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")
	var list []DeptR
	ta.Get("/system/dept/list").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).DecodeEnvelope("data", &list)
	if len(list) == 0 {
		t.Fatalf("dept list: %+v", list)
	}
	if list[0].DeptID != 100 {
		t.Fatalf("dept list root: %+v", list)
	}
}

// TestDictData 字典类型 → 字典数据联动。
func TestDictData(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")
	var list []DictDataR
	ta.Get("/system/dict/data/type/sys_user_sex").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).DecodeEnvelope("data", &list)
	if len(list) == 0 {
		t.Fatalf("dict data rows empty")
	}
	for _, d := range list {
		if d.DictType != "sys_user_sex" {
			t.Fatalf("dict data not filtered by type: got %s", d.DictType)
		}
	}
}

// TestReadyz 健康探针聚合 SQLite HealthChecker。
func TestReadyz(t *testing.T) {
	ta := newRuoYiApp(t)
	ta.Get("/readyz").Do().AssertStatus(200)
}

// TestCommonRoleReadOnly 普通角色（ry/role 2）可查询各子系统列表，写操作 403。
// 回归：schema.sql 曾漏配 role 2 的 sys_role_menu 授权，ry 登录后所有 RequirePerm 路由一律 403。
func TestCommonRoleReadOnly(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "ry", "admin123")

	for _, path := range []string{
		"/system/user/list", "/system/role/list", "/system/dept/list",
		"/system/post/list", "/system/dict/type/list", "/system/config/list",
	} {
		ta.Get(path).Header("Authorization", "Bearer "+token).Do().AssertStatus(200)
	}

	// 只读角色执行写操作 → 403（core RequirePerm 策略拦截）
	ta.Post("/system/user").Header("Authorization", "Bearer "+token).
		JSON(map[string]any{"userName": "x", "nickName": "x", "password": "Test@123456"}).
		Do().AssertStatus(403)
	ta.Delete("/system/post/4").Header("Authorization", "Bearer "+token).Do().AssertStatus(403)
}

// TestDuplicateUserNameConflict 重复 userName 新增 → 409 而非裸 500。
// 回归：唯一键预检查曾带 del_flag='0' 过滤，软删账号仍占 UNIQUE 键，重名新增撞唯一约束直返 500。
func TestDuplicateUserNameConflict(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")

	body := map[string]any{"userName": "dupuser", "nickName": "重复", "password": "Test@123456"}
	ta.Post("/system/user").Header("Authorization", "Bearer "+token).JSON(body).Do().AssertStatus(200)
	var list TableR[SysUser]
	ta.Get("/system/user/list?pageNum=1&pageSize=10&userName=dupuser").
		Header("Authorization", "Bearer "+token).Do().AssertStatus(200).Decode(&list)
	if len(list.Rows) != 1 {
		t.Fatalf("expected dupuser to exist once before delete, got %+v", list.Rows)
	}
	// 软删真实 ID 后再建同名 → 预检查必须仍能命中（UNIQUE 约束覆盖全部行）
	ta.Delete("/system/user/"+strconv.FormatInt(list.Rows[0].UserID, 10)).
		Header("Authorization", "Bearer "+token).Do().AssertStatus(200)
	resp := ta.Post("/system/user").Header("Authorization", "Bearer "+token).JSON(body).Do()
	resp.AssertStatus(409)
}
