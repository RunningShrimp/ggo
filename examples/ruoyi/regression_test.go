package main

import (
	"encoding/json"
	"testing"
)

func TestDeptDescendantsIncludesThirdLevel(t *testing.T) {
	ta, db, _ := newRuoYiAppWithOperLog(t)
	token := login(t, ta, "admin", "admin123")

	// Dept 103 has ancestors='0,100,101' (3rd-level descendant of dept 100).
	// Dept 1000 is an unrelated root-level sibling whose ancestors='0,1000' must NOT match deptId=100.
	if _, err := db.Exec(`INSERT INTO sys_dept (dept_id, parent_id, ancestors, dept_name, order_num, status, del_flag)
		VALUES (1000, 0, '0,1000', '干扰部门', 9, '0', '0')`); err != nil {
		t.Fatalf("insert decoy dept: %v", err)
	}
	for _, u := range []struct {
		name string
		dept int64
	}{
		{"deepuser", 103},
		{"decoyuser", 1000},
	} {
		ta.Post("/system/user").Header("Authorization", "Bearer "+token).JSON(map[string]any{
			"userName": u.name, "nickName": u.name, "password": "Test@123456",
			"deptId": u.dept, "roleIds": []int64{2}, "status": "0",
		}).Do().AssertStatus(200)
	}

	var list TableR[SysUser]
	ta.Get("/system/user/list?deptId=100&pageSize=50").
		Header("Authorization", "Bearer "+token).
		Do().AssertStatus(200).Decode(&list)

	var foundDeep, foundDecoy bool
	for _, u := range list.Rows {
		if u.UserName == "deepuser" {
			foundDeep = true
		}
		if u.UserName == "decoyuser" {
			foundDecoy = true
		}
	}
	if !foundDeep {
		t.Fatalf("expected 3rd-level descendant user deepuser (dept 103) under deptId=100, got %+v", list.Rows)
	}
	if foundDecoy {
		t.Fatalf("unexpected unrelated user decoyuser (dept 1000) under deptId=100, got %+v", list.Rows)
	}
}

func TestRemoteIPAndLoginLocation(t *testing.T) {
	ipCases := []struct {
		in, want string
	}{
		{"127.0.0.1:8080", "127.0.0.1"},
		{"[::1]:54321", "::1"},
		{"::1", "::1"},
		{"[fe80::1]", "fe80::1"},
		{"", ""},
	}
	for _, tc := range ipCases {
		if got := remoteIP(tc.in); got != tc.want {
			t.Errorf("remoteIP(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	locCases := []struct {
		ip, want string
	}{
		{"", "内网"},
		{"127.0.0.1", "内网"},
		{"::1", "内网"},
		{"10.0.0.1", "内网"},
		{"172.16.0.1", "内网"},
		{"172.31.255.254", "内网"},
		{"192.168.1.50", "内网"},
		{"fc00::1", "内网"},
		{"fe80::1", "内网"},
		{"::ffff:127.0.0.1", "内网"},
		{"172.15.255.254", "未知"},
		{"172.32.0.1", "未知"},
		{"8.8.8.8", "未知"},
	}
	for _, tc := range locCases {
		if got := loginLocation(tc.ip); got != tc.want {
			t.Errorf("loginLocation(%q) = %q, want %q", tc.ip, got, tc.want)
		}
	}
}

func TestNewAuthServiceRejectsNilDB(t *testing.T) {
	if _, err := NewAuthService(WithSecret([]byte("ruoyi-test-secret-32-bytes-long!"))); err == nil {
		t.Fatal("expected NewAuthService to reject nil db")
	}
}

func TestRuoYiP1DataAndUIRegressions(t *testing.T) {
	ta, db, _ := newRuoYiAppWithOperLog(t)
	adminToken := login(t, ta, "admin", "admin123")

	t.Run("user_add_without_password_uses_init_password", func(t *testing.T) {
		ta.Post("/system/user").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
			"userName": "initpwduser", "nickName": "初始密码用户", "deptId": 100, "roleIds": []int64{2}, "status": "0",
		}).Do().AssertStatus(200)
		login(t, ta, "initpwduser", "123456")
	})

	t.Run("load_user_and_by_id_populate_status", func(t *testing.T) {
		authSvc, err := NewAuthService(WithAuthDB(db), WithSecret([]byte("ruoyi-test-secret-32-bytes-long!")))
		if err != nil {
			t.Fatal(err)
		}
		u1, _, _, _, err := authSvc.LoadUser(t.Context(), "admin")
		if err != nil || u1.Status != "0" {
			t.Fatalf("LoadUser status = %q err = %v, want \"0\", nil", u1.Status, err)
		}
		u2, _, _, _, err := authSvc.LoadUserByID(t.Context(), 1)
		if err != nil || u2.Status != "0" {
			t.Fatalf("LoadUserByID status = %q err = %v, want \"0\", nil", u2.Status, err)
		}
	})

	t.Run("role_menu_tree_select_includes_button_perms", func(t *testing.T) {
		var tree MenuTreeResp
		ta.Get("/system/menu/roleMenuTreeselect/2").Header("Authorization", "Bearer "+adminToken).
			Do().AssertStatus(200).Decode(&tree)
		var foundButton bool
		var walk func(nodes []*TreeNode)
		walk = func(nodes []*TreeNode) {
			for _, n := range nodes {
				if n.ID == 1001 {
					foundButton = true
					return
				}
				walk(n.Children)
			}
		}
		walk(tree.Menus)
		if !foundButton {
			t.Fatalf("expected button perm menu 1001 in roleMenuTreeselect tree")
		}
	})

	t.Run("edit_dept_rejects_cycle_and_recomputes_descendants", func(t *testing.T) {
		// Moving dept 101 under its own child 103 must fail with 400.
		ta.Put("/system/dept").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
			"deptId": 101, "parentId": 103, "deptName": "深圳总公司", "orderNum": 1, "status": "0",
		}).Do().AssertStatus(400)

		// Moving dept 101 under dept 102 recomputes ancestors for 101 and its children (103, 104).
		ta.Put("/system/dept").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
			"deptId": 101, "parentId": 102, "deptName": "深圳总公司", "orderNum": 1, "status": "0",
		}).Do().AssertStatus(200)
		var anc101, anc103 string
		if err := db.QueryRow(`SELECT ancestors FROM sys_dept WHERE dept_id = 101`).Scan(&anc101); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`SELECT ancestors FROM sys_dept WHERE dept_id = 103`).Scan(&anc103); err != nil {
			t.Fatal(err)
		}
		if anc101 != "0,100,102" || anc103 != "0,100,102,101" {
			t.Fatalf("recomputed ancestors got (101=%q, 103=%q), want (\"0,100,102\", \"0,100,102,101\")", anc101, anc103)
		}
	})

	t.Run("edit_menu_rejects_cycle", func(t *testing.T) {
		// Menu 1 -> 100 -> 1001; moving menu 1 under 1001 must fail with 400.
		ta.Put("/system/menu").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
			"menuId": 1, "parentId": 1001, "menuName": "系统管理", "menuType": "M", "status": "0",
		}).Do().AssertStatus(400)
	})

	t.Run("menus_for_user_and_profile_filter_disabled_role_and_dedupe", func(t *testing.T) {
		authSvc, err := NewAuthService(WithAuthDB(db), WithSecret([]byte("ruoyi-test-secret-32-bytes-long!")))
		if err != nil {
			t.Fatal(err)
		}
		// Give user 2 (ry) another active role sharing menu 100 and check menus are deduplicated.
		ta.Post("/system/role").Header("Authorization", "Bearer "+adminToken).JSON(map[string]any{
			"roleName": "重复菜单角色", "roleKey": "duprole", "roleSort": 8, "status": "0",
			"menuIds": []int64{1, 100},
		}).Do().AssertStatus(200)
		if _, err := db.Exec(`INSERT OR IGNORE INTO sys_user_role (user_id, role_id) VALUES (2, 3)`); err != nil {
			t.Fatal(err)
		}
		menus, err := authSvc.menusForUser(t.Context(), 2)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[int64]bool{}
		for _, m := range menus {
			if seen[m.ID] {
				t.Fatalf("duplicate menu_id %d returned by menusForUser", m.ID)
			}
			seen[m.ID] = true
		}

		// Disable role 1 -> admin loses admin menus and roleGroup no longer lists 'admin'.
		if _, err := db.Exec(`UPDATE sys_role SET status = '1' WHERE role_id = 1`); err != nil {
			t.Fatal(err)
		}
		adminMenus, err := authSvc.menusForUser(t.Context(), 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(adminMenus) != 0 {
			t.Fatalf("expected disabled admin role to yield 0 menus for user 1, got %d", len(adminMenus))
		}
		var prof ProfileResp
		profBody := ta.Get("/system/user/profile").Header("Authorization", "Bearer "+adminToken).
			Do().AssertStatus(200).Body()
		if err := json.Unmarshal(profBody, &prof); err != nil {
			t.Fatal(err)
		}
		if _, hasAdmin := prof.RoleGroup["admin"]; hasAdmin {
			t.Fatalf("expected disabled admin role excluded from profile roleGroup, got %+v", prof.RoleGroup)
		}
	})
}
