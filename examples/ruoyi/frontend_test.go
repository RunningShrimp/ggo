package main

// 官方前端（RuoYi-Vue ruoyi-ui v3.9.2）登录后与各管理页所需的补充端点 E2E。
// 每条用例走真实 HTTP（testkit 驱动），断言若依响应形状（{code,msg,...}）。
// 注意：testkit.Decode 会对含 "data" 键的响应自动解包 data 载荷（见 testkit/assert.go），
// 因此期望 data 数组/对象的用例直接以载荷类型为解码目标。

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestCaptchaImage 验证码开关：公开端点，captchaEnabled=false 时前端跳过验证码。
func TestCaptchaImage(t *testing.T) {
	ta := newRuoYiApp(t)
	var resp struct {
		Code           int    `json:"code"`
		CaptchaEnabled bool   `json:"captchaEnabled"`
		UUID           string `json:"uuid"`
	}
	ta.Get("/captchaImage").Do().
		AssertStatus(200).Decode(&resp)
	if resp.Code != 200 || resp.CaptchaEnabled {
		t.Fatalf("captchaImage: %+v", resp)
	}

	// 对照：受保护端点无 token 必须拒绝（auth policy 显式声明生效）。
	ta.Get("/getRouters").Do().AssertStatus(401)
}

// TestGetRouters 动态路由树：admin 拿到 system 目录 + 子菜单。
func TestGetRouters(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")

	var routers []RouteNode
	ta.Get("/getRouters").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).DecodeEnvelope("data", &routers)
	if len(routers) == 0 {
		t.Fatalf("getRouters empty: %+v", routers)
	}
	sys := routers[0]
	if strings.TrimPrefix(sys.Path, "/") != "system" || len(sys.Children) == 0 {
		t.Fatalf("getRouters system root: %+v", sys)
	}
	child := sys.Children[0]
	if child.Component == "" || child.Meta == nil || child.Meta.Title == "" {
		t.Fatalf("router child meta/component: %+v", child)
	}
}

// TestUserBlankGet GET /system/user/（无 id）返回空 UserVo。
func TestUserBlankGet(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")

	var resp UserGetResp
	blankBody := ta.Get("/system/user/").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Body()
	if err := json.Unmarshal(blankBody, &resp); err != nil {
		t.Fatalf("user blank decode: %v", err)
	}
	if resp.Code != 200 || resp.Data == nil {
		t.Fatalf("user blank get: %+v", resp)
	}
	if len(resp.Posts) == 0 || len(resp.Roles) == 0 {
		t.Fatalf("user blank should populate posts and roles: %+v", resp)
	}
}

// TestUserStatusAndResetPwd 状态停用挡登录；重置密码后新密码可登录。
func TestUserStatusAndResetPwd(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")

	var r R
	ta.Put("/system/user/changeStatus").JSON(map[string]any{"userId": 2, "status": "1"}).
		Header("Authorization", "Bearer "+token).Do().AssertStatus(200).Decode(&r)
	if r.Code != 200 {
		t.Fatalf("changeStatus: %+v", r)
	}
	// 停用后 ry 无法登录（401）。
	ta.Post("/login").JSON(map[string]string{"username": "ry", "password": "admin123"}).
		Do().AssertStatus(401)
	// 恢复 + 重置密码。
	ta.Put("/system/user/changeStatus").JSON(map[string]any{"userId": 2, "status": "0"}).
		Header("Authorization", "Bearer "+token).Do().AssertStatus(200)
	ta.Put("/system/user/resetPwd").JSON(map[string]any{"userId": 2, "password": "ry123456"}).
		Header("Authorization", "Bearer "+token).Do().AssertStatus(200).Decode(&r)
	if r.Code != 200 {
		t.Fatalf("resetPwd: %+v", r)
	}
	login(t, ta, "ry", "ry123456")
}

// TestUserAuthRole 授权角色回显与改绑（前端 authRole 页）。
func TestUserAuthRole(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")

	var view UserAuthRoleResp
	ta.Get("/system/user/authRole/2").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&view)
	if view.Code != 200 || view.User == nil || view.User.UserID != 2 || len(view.Roles) == 0 {
		t.Fatalf("authRole view: %+v", view)
	}

	var r R
	ta.Put("/system/user/authRole?userId=2&roleIds=1,2").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&r)
	if r.Code != 200 {
		t.Fatalf("insert authRole: %+v", r)
	}
	ta.Get("/system/user/authRole/2").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&view)
	flagged := 0
	for _, r := range view.Roles {
		if r.Flag {
			flagged++
		}
	}
	if flagged != 2 {
		t.Fatalf("authRole after bind flagged: %+v", view.Roles)
	}
}

// TestUserProfile 个人中心：资料回显、改资料、改密码（v3.9.2 body 传参）。
func TestUserProfile(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")

	var prof ProfileResp
	profBody := ta.Get("/system/user/profile").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Body()
	if err := json.Unmarshal(profBody, &prof); err != nil {
		t.Fatalf("profile decode: %v", err)
	}
	if prof.Code != 200 || prof.Data == nil || prof.Data.UserName != "admin" {
		t.Fatalf("profile: %+v", prof)
	}

	var r R
	ta.Put("/system/user/profile").JSON(map[string]string{"nickName": "管理员二号", "sex": "1"}).
		Header("Authorization", "Bearer "+token).Do().AssertStatus(200).Decode(&r)
	if r.Code != 200 {
		t.Fatalf("editProfile: %+v", r)
	}

	ta.Put("/system/user/profile/updatePwd").
		JSON(map[string]string{"oldPassword": "admin123", "newPassword": "admin1234"}).
		Header("Authorization", "Bearer "+token).Do().AssertStatus(200).Decode(&r)
	if r.Code != 200 {
		t.Fatalf("updatePwd: %+v", r)
	}
	// 旧密码失效、新密码可登录。
	ta.Post("/login").JSON(map[string]string{"username": "admin", "password": "admin123"}).
		Do().AssertStatus(401)
	login(t, ta, "admin", "admin1234")
}

// TestRoleAuthUsers 角色授权用户列表 + 批量/单个取消 + 批量授权 + 状态 + 数据权限。
func TestRoleAuthUsers(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")

	// ry(2) 已挂角色 2；admin(1) 未挂。
	var allocated TableR[AuthUserR]
	ta.Get("/system/role/authUser/allocatedList?roleId=2&pageNum=1&pageSize=10").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&allocated)
	if allocated.Total != 1 || allocated.Rows[0].UserID != 2 {
		t.Fatalf("allocatedList: %+v", allocated)
	}
	var unallocated TableR[AuthUserR]
	ta.Get("/system/role/authUser/unallocatedList?roleId=2&pageNum=1&pageSize=10&userName=admin").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&unallocated)
	if unallocated.Total != 1 || unallocated.Rows[0].UserID != 1 {
		t.Fatalf("unallocatedList: %+v", unallocated)
	}

	var r R
	// 批量取消（v3.9.2 用 params → query）。
	ta.Put("/system/role/authUser/cancelAll?roleId=2&userIds=2").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&r)
	ta.Get("/system/role/authUser/allocatedList?roleId=2&pageNum=1&pageSize=10").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&allocated)
	if allocated.Total != 0 {
		t.Fatalf("after cancelAll: %+v", allocated)
	}
	// 批量授权 + 单个取消。
	ta.Put("/system/role/authUser/selectAll?roleId=2&userIds=2").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&r)
	ta.Put("/system/role/authUser/cancel").JSON(map[string]int64{"userId": 2, "roleId": 2}).
		Header("Authorization", "Bearer "+token).Do().AssertStatus(200).Decode(&r)
	if r.Code != 200 {
		t.Fatalf("cancel: %+v", r)
	}

	// 角色状态（query 传参，复刻 SysRoleController）。
	ta.Put("/system/role/changeStatus?roleId=2&status=1").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&r)
	if r.Code != 200 {
		t.Fatalf("role changeStatus: %+v", r)
	}

	// 数据权限改本部门及以下 → deptTree checkedKeys 回显。
	ta.Put("/system/role/dataScope").JSON(map[string]any{"roleId": 2, "dataScope": "2", "deptIds": []int64{100, 101}}).
		Header("Authorization", "Bearer "+token).Do().AssertStatus(200).Decode(&r)
	var tree MenuTreeResp
	ta.Get("/system/role/deptTree/2").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&tree)
	if tree.Code != 200 || len(tree.CheckedKeys) != 2 || tree.CheckedKeys[0] != 100 || tree.CheckedKeys[1] != 101 {
		t.Fatalf("role deptTree: %+v", tree)
	}
}

// TestMenuDeptTreeSelects 菜单/部门下拉树 + 角色菜单授权树 + 排序保存。
func TestMenuDeptTreeSelects(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")

	var menuTree []*TreeNode
	ta.Get("/system/menu/treeselect").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).DecodeEnvelope("data", &menuTree)
	if len(menuTree) == 0 || menuTree[0].ID != 1 || menuTree[0].Label != "系统管理" || len(menuTree[0].Children) == 0 {
		t.Fatalf("menu treeselect: %+v", menuTree)
	}

	var roleMenu MenuTreeResp
	ta.Get("/system/menu/roleMenuTreeselect/2").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&roleMenu)
	if len(roleMenu.Menus) == 0 || roleMenu.CheckedKeys == nil {
		t.Fatalf("roleMenuTreeselect: %+v", roleMenu)
	}

	var r R
	ta.Put("/system/menu/updateSort").JSON(map[string]string{"menuIds": "100,101", "orderNums": "9,8"}).
		Header("Authorization", "Bearer "+token).Do().AssertStatus(200).Decode(&r)
	if r.Code != 200 {
		t.Fatalf("menu updateSort: %+v", r)
	}
	ta.Put("/system/dept/updateSort").JSON(map[string]string{"deptIds": "101,102", "orderNums": "3,4"}).
		Header("Authorization", "Bearer "+token).Do().AssertStatus(200).Decode(&r)
	if r.Code != 200 {
		t.Fatalf("dept updateSort: %+v", r)
	}
}

// TestDeptTreeSelectAndExclude 部门下拉树与编辑页排除子树。
func TestDeptTreeSelectAndExclude(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")

	var tree []*TreeNode
	ta.Get("/system/dept/treeselect").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).DecodeEnvelope("data", &tree)
	if len(tree) == 0 || tree[0].ID != 100 || len(tree[0].Children) == 0 {
		t.Fatalf("dept treeselect: %+v", tree)
	}

	var list []DeptR
	ta.Get("/system/dept/list/exclude/101").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).DecodeEnvelope("data", &list)
	has101, has100 := false, false
	for _, d := range list {
		switch d.DeptID {
		case 101:
			has101 = true
		case 100:
			has100 = true
		}
	}
	if has101 || !has100 {
		t.Fatalf("dept exclude 101: %+v", list)
	}
}

// TestDictAuxEndpoints 字典下拉（optionselect）、分页数据、增改删、type 下拉。
func TestDictAuxEndpoints(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")

	var opts []DictTypeR
	ta.Get("/system/dict/type/optionselect").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).DecodeEnvelope("data", &opts)
	if len(opts) != 3 {
		t.Fatalf("dict type optionselect: %+v", opts)
	}

	// dict/data 页表格（分页 + 过滤）。
	var page TableR[DictDataR]
	ta.Get("/system/dict/data/list?dictType=sys_user_sex&pageNum=1&pageSize=2").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&page)
	if page.Total != 3 || len(page.Rows) != 2 || page.Rows[0].DictLabel == "" {
		t.Fatalf("dict data paged: %+v", page)
	}

	// 前端下拉（GET /system/dict/data/type/{dictType}）。
	var selects []DictDataR
	ta.Get("/system/dict/data/type/sys_user_sex").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).DecodeEnvelope("data", &selects)
	if len(selects) != 3 || selects[0].DictValue == "" {
		t.Fatalf("dict data type: %+v", selects)
	}

	// 增改删。
	var r R
	ta.Post("/system/dict/data").JSON(map[string]any{
		"dictSort": 9, "dictLabel": "机密", "dictValue": "9", "dictType": "sys_user_sex", "status": "0",
	}).Header("Authorization", "Bearer "+token).Do().AssertStatus(200).Decode(&r)
	if r.Code != 200 {
		t.Fatalf("add dict data: %+v", r)
	}
	ta.Get("/system/dict/data/type/sys_user_sex").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).DecodeEnvelope("data", &selects)
	if len(selects) != 4 {
		t.Fatalf("dict data after add: %d", len(selects))
	}
	ta.Put("/system/dict/data").JSON(map[string]any{
		"dictCode": 1, "dictSort": 1, "dictLabel": "男改", "dictValue": "0", "dictType": "sys_user_sex",
	}).Header("Authorization", "Bearer "+token).Do().AssertStatus(200).Decode(&r)
	ta.Get("/system/dict/data/type/sys_user_sex").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).DecodeEnvelope("data", &selects)
	if selects[0].DictLabel != "男改" {
		t.Fatalf("dict data after edit: %+v", selects[0])
	}
	ta.Delete("/system/dict/data/4").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&r)
	if r.Code != 200 {
		t.Fatalf("del dict data: %+v", r)
	}
	// 详情 + 缓存刷新。
	var one DictDataR
	ta.Get("/system/dict/data/1").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).DecodeEnvelope("data", &one)
	if one.DictCode != 1 {
		t.Fatalf("get dict data: %+v", one)
	}
	ta.Delete("/system/dict/type/refreshCache").Header("Authorization", "Bearer "+token).Do().AssertStatus(200)
	ta.Delete("/system/config/refreshCache").Header("Authorization", "Bearer "+token).Do().AssertStatus(200)
}

// TestPostCRUDAndAssignmentGuard 岗位增改删 + 已分配岗位删除保护（400）。
func TestPostCRUDAndAssignmentGuard(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")

	var list TableR[PostR]
	ta.Get("/system/post/list?pageNum=1&pageSize=10").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&list)
	if list.Code != 200 || list.Total < 1 {
		t.Fatalf("post list: %+v", list)
	}
	var one PostR
	ta.Get("/system/post/2").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).DecodeEnvelope("data", &one)
	if one.PostID != 2 {
		t.Fatalf("get post: %+v", one)
	}

	var r R
	ta.Post("/system/post").JSON(map[string]any{
		"postCode": "qa", "postName": "测试岗", "postSort": 9, "status": "0",
	}).Header("Authorization", "Bearer "+token).Do().AssertStatus(200).Decode(&r)
	if r.Code != 200 {
		t.Fatalf("add post: %+v", r)
	}
	ta.Put("/system/post").JSON(map[string]any{
		"postId": 2, "postCode": "mgr", "postName": "项目经理改", "postSort": 2, "status": "0",
	}).Header("Authorization", "Bearer "+token).Do().AssertStatus(200).Decode(&r)
	if r.Code != 200 {
		t.Fatalf("edit post: %+v", r)
	}

	// 已分配（sys_user_post 种子 1→1）的岗位删除必须被拒。
	ta.Delete("/system/post/1").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(400)
	// 未分配岗位可删。
	ta.Delete("/system/post/3").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&r)
	if r.Code != 200 {
		t.Fatalf("del post: %+v", r)
	}
}

// TestNoticeCRUD 公告增改删查。
func TestNoticeCRUD(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")

	var list TableR[NoticeR]
	ta.Get("/system/notice/list?pageNum=1&pageSize=10").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&list)
	if list.Code != 200 || list.Total != 1 {
		t.Fatalf("notice list: %+v", list)
	}
	var one NoticeR
	ta.Get("/system/notice/1").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).DecodeEnvelope("data", &one)
	if one.NoticeID != 1 || one.NoticeTitle == "" {
		t.Fatalf("get notice: %+v", one)
	}

	var r R
	ta.Post("/system/notice").JSON(map[string]string{
		"noticeTitle": "公告二号", "noticeType": "2", "noticeContent": "<p>hi</p>",
	}).Header("Authorization", "Bearer "+token).Do().AssertStatus(200).Decode(&r)
	if r.Code != 200 {
		t.Fatalf("add notice: %+v", r)
	}
	ta.Put("/system/notice").JSON(map[string]any{
		"noticeId": 1, "noticeTitle": "公告一号改", "noticeType": "1", "noticeContent": "<p>yo</p>",
	}).Header("Authorization", "Bearer "+token).Do().AssertStatus(200).Decode(&r)
	if r.Code != 200 {
		t.Fatalf("edit notice: %+v", r)
	}
	ta.Get("/system/notice/1").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).DecodeEnvelope("data", &one)
	if one.NoticeTitle != "公告一号改" {
		t.Fatalf("notice after edit: %+v", one)
	}
	ta.Delete("/system/notice/1").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&r)
	ta.Get("/system/notice/1").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(404)
}

// TestOperLogAux 操作日志删除与清空。
func TestOperLogAux(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")

	var r R
	ta.Delete("/monitor/operlog/999").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&r)
	if r.Code != 200 {
		t.Fatalf("del operlog: %+v", r)
	}
	ta.Delete("/monitor/operlog/clean").Header("Authorization", "Bearer "+token).Do().
		AssertStatus(200).Decode(&r)
	if r.Code != 200 {
		t.Fatalf("clean operlog: %+v", r)
	}
}
