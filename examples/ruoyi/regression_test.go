package main

import (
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
